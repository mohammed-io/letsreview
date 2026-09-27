package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/runner"
	"github.com/mohammed-io/letsreview/internal/store"
)

// debugPipeline enables per-request branch tracing on the pipeline snapshot
// (stderr). Opt-in via LETSREVIEW_PIPELINE_DEBUG=1.
var debugPipeline = os.Getenv("LETSREVIEW_PIPELINE_DEBUG") == "1"

// The review-pipeline run lifecycle — at most one live *layergen.Pipeline
// per project, its admission, run rows, retries and shutdown — lives in
// internal/runner (Server.Runner). This file keeps the HTTP surface
// (start/retry/stop/log/inputs) and the snapshot reconstruction the UI
// polls: live-pipe snapshot, newest run row, or persisted state machine.
// Pipelines start at boot with --generate-layers or on demand through the
// retry endpoint; the UI polls the snapshot and shows generating/failed
// states with per-pass timings and a retry action.

// pipelineGenOpts is the template for on-demand pipeline runs (harness/model
// per pass, timeout). RepoPath/BaseRef/OutDir are filled per project.
func WithPipelineOptions(opts layergen.Options) Option {
	return func(s *Server) { s.pipelineGenOpts = opts }
}

// pipelinePassTitles re-attaches the human pass titles when a finished run
// is served from pipeline_runs rows (the store persists pass records
// without them). Mirrors layergen's display names.
var pipelinePassTitles = map[layergen.PassName]string{
	layergen.PassLayers:   "Layering",
	layergen.PassDescribe: "Summaries",
	layergen.PassSecurity: "Security analysis",
	layergen.PassReview:   "Code review",
	layergen.PassDiagrams: "Diagrams",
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
// diff. A static file with no pipeline history counts as ready; a pipeline
// run counts once its layers pass is done for this diff hash. Anything
// else (running, failed, stale) means the grouping is previous-run data.
func (s *Server) layersReadyFor(projectID, layersPath, diffHash string) bool {
	if layersPath == "" || !fileExists(layersPath) {
		return false
	}
	snap := s.pipelineSnapshot(projectID)
	if snap.Overall == layergen.PassIdle {
		return true
	}
	if snap.DiffHash != "" && snap.DiffHash != diffHash {
		return false
	}
	for _, p := range snap.Passes {
		if p.Name == layergen.PassLayers {
			return p.Status == layergen.PassDone
		}
	}
	return false
}

// stackArtifactDir resolves the LEGACY shared artifact directory for a
// project (pre-DB layout: the four JSONs at the root). Content written
// since QALAMIO-54 lives under runs/<runID>/ and serves from the DB; this
// fallback keeps old dirs and startup replay flags working.
func (s *Server) stackArtifactDir(projectID string) (string, bool) {
	project, ok := s.project(projectID)
	if !ok {
		return "", false
	}
	dir := defaultPipelineDir(project.RepoPath)
	if dir == "" {
		return "", false
	}
	if fileExists(filepath.Join(dir, "layers-output.json")) ||
		fileExists(filepath.Join(dir, "findings-output.json")) {
		return dir, true
	}
	return "", false
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// layerPassState converts a stored pass record back into the wire shape,
// re-attaching the display title the store does not persist.
func layerPassState(p store.PassState) layergen.PassState {
	title := pipelinePassTitles[layergen.PassName(p.Name)]
	if title == "" {
		title = p.Name
	}
	return layergen.PassState{
		Name:       layergen.PassName(p.Name),
		Title:      title,
		Status:     layergen.PassStatus(p.Status),
		Harness:    p.Harness,
		Model:      p.Model,
		Attempt:    p.Attempt,
		StartedAt:  p.StartedAt,
		FinishedAt: p.FinishedAt,
		DurationMs: p.DurationMs,
		Error:      p.Error,
	}
}

// runRowStatus converts the newest pipeline_runs row into a UI snapshot.
// The recorded passes overlay the pending four-pass shape so partial rows
// (passes are recorded as they finish) still render every pass. A ready row
// (empty-diff skip) reports false: nothing was generated, and the honest
// answer is the persisted state or the idle shape.
func runRowStatus(tmpl layergen.Options, run store.PipelineRun) (layergen.PipelineStatus, bool) {
	var overall layergen.PassStatus
	switch run.State {
	case store.RunRunning:
		overall = layergen.PassRunning
	case store.RunSuccessful:
		overall = layergen.PassDone
	case store.RunErrored:
		overall = layergen.PassFailed
	default: // ready: finished without an AI run
		return layergen.PipelineStatus{}, false
	}
	snap := layergen.NewPipeline(tmpl).Snapshot()
	var recorded []store.PassState
	if err := json.Unmarshal(run.Passes, &recorded); err != nil {
		recorded = nil
	}
	byName := make(map[string]store.PassState, len(recorded))
	for _, p := range recorded {
		byName[p.Name] = p
	}
	for i := range snap.Passes {
		if rec, ok := byName[string(snap.Passes[i].Name)]; ok {
			snap.Passes[i] = layerPassState(rec)
		}
	}
	updatedAt := run.CreatedAt
	if run.StartedAt != nil {
		updatedAt = *run.StartedAt
	}
	if run.ErroredAt != nil {
		updatedAt = *run.ErroredAt
	}
	if run.SuccessAt != nil {
		updatedAt = *run.SuccessAt
	}
	snap.Overall = overall
	snap.UpdatedAt = updatedAt
	snap.DiffHash = run.DiffHash
	snap.RunID = run.RunID
	return snap, true
}

func (s *Server) pipelineSnapshot(projectID string) layergen.PipelineStatus {
	pipe := s.Runner.Live(projectID)
	tmpl := s.pipelineGenOpts
	if pipe != nil {
		snap := pipe.Snapshot()
		if debugPipeline {
			fmt.Fprintf(os.Stderr, "[pipeline-debug] live pipe project=%s overall=%s diffHash=%q\n", projectID, snap.Overall, snap.DiffHash)
		}
		return snap
	}
	// No live run: the newest recorded run row is the honest answer — it
	// survives restarts and joining processes.
	if runs, err := s.store.db.ListRuns(projectID, 1); err != nil {
		if debugPipeline {
			fmt.Fprintf(os.Stderr, "[pipeline-debug] run rows read failed project=%s err=%v\n", projectID, err)
		}
	} else if len(runs) > 0 {
		if snap, ok := runRowStatus(tmpl, runs[0]); ok {
			if debugPipeline {
				fmt.Fprintf(os.Stderr, "[pipeline-debug] run row project=%s overall=%s diffHash=%q\n", projectID, snap.Overall, snap.DiffHash)
			}
			return snap
		}
	}
	// Else the persisted state machine (if this repo ever ran one).
	if project, ok := s.project(projectID); ok {
		state, err := layergen.LoadPersistedState(layergen.DefaultStatePath(project.RepoPath))
		if err == nil {
			normalizePersistedPasses(state)
			if debugPipeline {
				fmt.Fprintf(os.Stderr, "[pipeline-debug] persisted project=%s overall=%s diffHash=%q\n", projectID, state.Overall, state.DiffHash)
			}
			return state.Status()
		}
		if debugPipeline {
			fmt.Fprintf(os.Stderr, "[pipeline-debug] persisted read failed project=%s err=%v\n", projectID, err)
		}
	}
	// Nothing recorded at all: report the pending shape (with resolved
	// harness/model) so the UI can show "not generated yet" instead of an
	// error.
	snap := layergen.NewPipeline(tmpl).Snapshot()
	if debugPipeline {
		fmt.Fprintf(os.Stderr, "[pipeline-debug] fallback idle project=%s\n", projectID)
	}
	return snap
}

// normalizePersistedPasses upgrades persisted states missing passes to
// the current five-pass shape: a pending describe inserted after layers,
// then a pending diagrams after layers as well (QALAMIO-55 — diagrams
// left the describe pass). The stored overall is left untouched — a
// completed old run stays completed; the pending rows invite
// regeneration without rewriting history. layersReadyFor still sees the
// done layers pass underneath.
func normalizePersistedPasses(state *layergen.PersistedState) {
	has := func(name layergen.PassName) bool {
		for _, p := range state.Passes {
			if p.Name == name {
				return true
			}
		}
		return false
	}
	layersIdx := len(state.Passes)
	for i, p := range state.Passes {
		if p.Name == layergen.PassLayers {
			layersIdx = i + 1
			break
		}
	}
	if !has(layergen.PassDescribe) {
		pending := layergen.PassState{
			Name:   layergen.PassDescribe,
			Title:  pipelinePassTitles[layergen.PassDescribe],
			Status: layergen.PassPending,
		}
		state.Passes = append(state.Passes[:layersIdx:layersIdx], append([]layergen.PassState{pending}, state.Passes[layersIdx:]...)...)
		layersIdx++
	}
	if !has(layergen.PassDiagrams) {
		diagramsIdx := layersIdx
		for i, p := range state.Passes {
			if p.Name == layergen.PassDescribe {
				diagramsIdx = i + 1
				break
			}
		}
		pending := layergen.PassState{
			Name:   layergen.PassDiagrams,
			Title:  pipelinePassTitles[layergen.PassDiagrams],
			Status: layergen.PassPending,
		}
		state.Passes = append(state.Passes[:diagramsIdx:diagramsIdx], append([]layergen.PassState{pending}, state.Passes[diagramsIdx:]...)...)
	}
}

func (s *Server) pipelineFor(w http.ResponseWriter, r *http.Request, projectID string) {
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	snapshot := s.pipelineSnapshot(projectID)
	// Provenance: when the snapshot records the diff it was generated from,
	// compare against the live diff so the UI can say "from a previous run"
	// instead of presenting stale layers as current. A moved HEAD commit
	// (rebase, amend) invalidates too, even when the diff hash survived.
	if current, ok := s.currentDiffHash(r, projectID); ok && snapshot.DiffHash != "" {
		stale := current != snapshot.DiffHash
		snapshot.Stale = &stale
	}
	if snapshot.Stale == nil || !*snapshot.Stale {
		if project, ok := s.project(projectID); ok {
			run, _, err := s.store.db.LatestRunArtifact(projectID, store.ArtifactLayers)
			if err == nil && run.HeadCommit != "" {
				if head := gitdiff.HeadCommit(r.Context(), project.RepoPath); head != "" && head != run.HeadCommit {
					stale := true
					snapshot.Stale = &stale
				}
			}
		}
	}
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
