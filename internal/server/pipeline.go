package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/runner"
	"github.com/mohammed-io/letsreview/internal/store"
)

// debugPipeline enables per-request branch tracing on the boot prune
// (stderr). Opt-in via LETSREVIEW_PIPELINE_DEBUG=1. The snapshot
// reconstruction tracing lives in internal/server/pipeline behind the
// same opt-in.
var debugPipeline = os.Getenv("LETSREVIEW_PIPELINE_DEBUG") == "1"

// The review-pipeline run lifecycle — at most one live *layergen.Pipeline
// per project, its admission, run rows, retries and shutdown — lives in
// internal/runner (Server.Runner), and the snapshot reconstruction the UI
// polls lives in internal/server/pipeline (Server.Pipeline). This file
// keeps the HTTP surface (start/retry/stop/log/inputs/status) as thin
// delegation. Pipelines start at boot with --generate-layers or on demand
// through the retry endpoint; the UI polls the snapshot and shows
// generating/failed states with per-pass timings and a retry action.

// pipelineGenOpts is the template for on-demand pipeline runs (harness/model
// per pass, timeout). RepoPath/BaseRef/OutDir are filled per project.
func WithPipelineOptions(opts layergen.Options) Option {
	return func(s *Server) { s.pipelineGenOpts = opts }
}

// StartPipeline creates the project's pipeline and runs it in the
// background — a thin delegation to the run manager (Server.Runner), which
// owns admission, the run row, the callbacks and the run goroutine. A
// second call while a run is in flight is a no-op returning the live pipe.
// An empty review scope (no differences, whitespace-trimmed) starts
// nothing and returns ErrEmptyDiff: callers skip the pipeline instead of
// failing it. Draining returns runner.ErrDraining.
func (s *Server) StartPipeline(ctx context.Context, projectID string, opts layergen.Options) (*layergen.Pipeline, error) {
	res, err := s.Runner.Start(ctx, runner.StartSpec{ProjectID: projectID, Harness: opts})
	if err != nil {
		return nil, err
	}
	return res.Pipe, nil
}

// layersReadyFor reports whether the layers artifact reflects the current
// diff — thin delegation to the pipeline service.
func (s *Server) layersReadyFor(projectID, layersPath, diffHash string) bool {
	return s.Pipeline.LayersReady(projectID, layersPath, diffHash)
}

// stackArtifactDir resolves the LEGACY shared artifact directory for a
// project — thin delegation to the pipeline service.
func (s *Server) stackArtifactDir(projectID string) (string, bool) {
	return s.Pipeline.StackArtifactDir(projectID)
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func (s *Server) pipelineFor(w http.ResponseWriter, r *http.Request, projectID string) {
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	snapshot := s.Pipeline.Snapshot(projectID)
	s.Pipeline.MarkStale(r.Context(), projectID, &snapshot)
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *Server) pipelineRetryFor(w http.ResponseWriter, r *http.Request, projectID string) {
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	var req struct {
		Pass string `json:"pass"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	var from layergen.PassName
	switch req.Pass {
	case "", "layers", "describe", "security", "review", "diagrams":
		from = layergen.PassName(req.Pass)
	default:
		writeError(w, http.StatusBadRequest, errors.New("pass must be layers, describe, security, review, diagrams, or empty"))
		return
	}

	if s.Runner.Live(projectID) == nil {
		// First run: act as the Generate button — unless there is nothing
		// to review, which is a no-op rather than a failure. The runner
		// fills RepoPath/BaseRef/OutDir from the project and defaults.
		pipe, err := s.StartPipeline(r.Context(), projectID, s.pipelineGenOpts)
		if errors.Is(err, layergen.ErrEmptyDiff) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "empty", "message": "no differences to review"})
			return
		}
		if errors.Is(err, runner.ErrAlreadyStarting) {
			writeError(w, http.StatusConflict, errors.New("a pipeline run is already starting"))
			return
		}
		if err != nil || pipe == nil {
			writeError(w, http.StatusInternalServerError, errors.New("could not start pipeline"))
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
		return
	}
	if from == "" {
		// Resume-from-first-unfinished re-runs a tail of passes, so it
		// still needs the whole pipeline idle; the runner rejects with
		// the running pass's title while one is live.
		if err := s.Runner.RetryFrom(r.Context(), projectID); err != nil {
			var busy *runner.PassBusyError
			if errors.As(err, &busy) {
				writeError(w, http.StatusConflict, busy)
				return
			}
			writeError(w, http.StatusServiceUnavailable, errors.New("server is shutting down"))
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying"})
		return
	}
	// Lone-pass retry: exactly one pass re-runs against the run's
	// immutable snapshot, even while a different pass is still running.
	// Only the target pass itself being live rejects the request.
	if err := s.Runner.RetryPass(r.Context(), projectID, from); err != nil {
		var busy *runner.TargetPassBusyError
		if errors.As(err, &busy) {
			writeError(w, http.StatusConflict, busy)
			return
		}
		writeError(w, http.StatusServiceUnavailable, errors.New("server is shutting down"))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying", "pass": string(from)})
}

func (s *Server) projectPipeline(w http.ResponseWriter, r *http.Request) {
	s.pipelineFor(w, r, r.PathValue("projectID"))
}

// projectPipelineLog serves GET /api/projects/{projectID}/change-stack/
// pipeline/log?pass=<name> — the captured agent stdout of one pass of the
// project's newest run (CI-style logs, QALAMIO-52). The log carries every
// invocation within the pass: primary run, retry attempts, and corroborat-
// ing second opinions, each under its own header line. Pass is required;
// a pass that has not logged anything yet answers 404 so the UI can say
// "waiting for output".
func (s *Server) projectPipelineLog(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	pass := r.URL.Query().Get("pass")
	switch pass {
	case "layers", "describe", "security", "review", "diagrams":
	default:
		writeError(w, http.StatusBadRequest, errors.New("pass must be layers, describe, security, review, or diagrams"))
		return
	}
	runs, err := s.store.db.ListRuns(projectID, 1)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if len(runs) == 0 {
		writeError(w, http.StatusNotFound, errors.New("no pipeline run for project"))
		return
	}
	run := runs[0]
	logRec, err := s.store.db.GetPassLog(run.ID, pass)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{
			"pass": pass, "runId": run.RunID, "state": run.State, "log": "", "truncated": false,
		})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pass": pass, "runId": run.RunID, "state": run.State,
		"log": logRec.Log, "truncated": logRec.Truncated, "updatedAt": logRec.UpdatedAt,
	})
}

// projectPipelineInputs serves GET /api/projects/{projectID}/change-stack/
// pipeline/inputs?pass=<name> — the per-invocation input inspector
// (QALAMIO-65): every harness invocation's full inputs for one pass of the
// project's newest run — the rendered prompt, the resolved command line
// (bin + argv + working dir), and the staged payload files with their
// content. Captured at invocation start, immutable once written, so a
// running pass already answers with its live invocation. Pass is required;
// a pass with no captured invocation yet answers 200 with an empty list
// so the UI can render the collapsed section from the first paint.
func (s *Server) projectPipelineInputs(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	pass := r.URL.Query().Get("pass")
	switch pass {
	case "layers", "describe", "security", "review", "diagrams":
	default:
		writeError(w, http.StatusBadRequest, errors.New("pass must be layers, describe, security, review, or diagrams"))
		return
	}
	runs, err := s.store.db.ListRuns(projectID, 1)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if len(runs) == 0 {
		writeError(w, http.StatusNotFound, errors.New("no pipeline run for project"))
		return
	}
	run := runs[0]
	invocations, err := s.store.db.GetPassInputs(run.ID, pass)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{
			"pass": pass, "runId": run.RunID, "state": run.State, "invocations": []any{},
		})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pass": pass, "runId": run.RunID, "state": run.State, "invocations": invocations,
	})
}

// projectPipelineStop serves POST /api/projects/{projectID}/change-stack/
// pipeline/stop — gracefully stops the project's live pipeline run or
// lone-pass retry. Every tracked run context cancels; layergen SIGTERMs
// each harness process group (SIGKILL after a 3s grace), the affected
// passes fail with the cancellation reason, and the run lands in the
// store as errored — retryable like any other failure. Answers 409 when
// nothing is running.
func (s *Server) projectPipelineStop(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	if s.Runner.CancelProject(projectID) == 0 {
		writeError(w, http.StatusConflict, errors.New("no pipeline run in progress"))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "stopping"})
}

func (s *Server) projectPipelineRetry(w http.ResponseWriter, r *http.Request) {
	s.pipelineRetryFor(w, r, r.PathValue("projectID"))
}
