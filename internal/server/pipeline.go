package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/mohammed-io/letsreview/internal/layergen"
)

// debugPipeline enables per-request branch tracing on the pipeline snapshot
// (stderr). Opt-in via LETSREVIEW_PIPELINE_DEBUG=1.
var debugPipeline = os.Getenv("LETSREVIEW_PIPELINE_DEBUG") == "1"

// This file owns the review-pipeline state machine on the server side. Each
// project gets at most one *layergen.Pipeline (three passes: layers,
// security, review). The pipeline runs in the background — started at boot
// with --generate-layers or on demand through the retry endpoint — while the
// UI polls its snapshot and shows generating/failed states with per-pass
// timings and a retry action.

// pipelineGenOpts is the template for on-demand pipeline runs (harness/model
// per pass, timeout). RepoPath/BaseRef/OutDir are filled per project.
func WithPipelineOptions(opts layergen.Options) Option {
	return func(s *Server) { s.pipelineGenOpts = opts }
}

// StartPipeline creates the project's pipeline and runs it in the background.
// A second call while a run is in flight is a no-op returning the live pipe.
func (s *Server) StartPipeline(ctx context.Context, projectID string, opts layergen.Options) *layergen.Pipeline {
	s.pipelineMu.Lock()
	if pipe, ok := s.pipelines[projectID]; ok && pipe.Running() {
		s.pipelineMu.Unlock()
		return pipe
	}
	project, ok := s.project(projectID)
	s.pipelineMu.Unlock()
	if !ok {
		return nil
	}
	if opts.RepoPath == "" {
		opts.RepoPath = project.RepoPath
	}
	if opts.BaseRef == "" {
		opts.BaseRef = s.baseRef
	}
	if opts.OutDir == "" {
		opts.OutDir = defaultPipelineDir(project.RepoPath)
	}
	// Publish the artifact paths up front (files appear as passes finish) so
	// stack revisions pick up each pass the moment it lands. Publishing only
	// at pipeline end made stackFor rebuild with the startup paths — an empty
	// layer set — and cache that until the whole pipeline finished.
	s.pipelineMu.Lock()
	art := s.pipelineArtifacts[projectID]
	art.LayersPath = filepath.Join(opts.OutDir, "layers-output.json")
	art.SecurityPath = filepath.Join(opts.OutDir, "security-output.json")
	art.ReviewPath = filepath.Join(opts.OutDir, "review-output.json")
	art.FindingsPath = filepath.Join(opts.OutDir, "findings-output.json")
	s.pipelineArtifacts[projectID] = art
	s.pipelineMu.Unlock()
	prevOnPass := opts.OnPass
	var pipe *layergen.Pipeline
	opts.OnPass = func(ps layergen.PassState) {
		// Only the CURRENT pipeline may refresh UI state: a retired run
		// finishing late must never replace what a newer run published.
		s.pipelinePassDone(projectID, pipe)
		if prevOnPass != nil {
			prevOnPass(ps)
		}
	}
	pipe = layergen.NewPipeline(opts)
	s.pipelineMu.Lock()
	s.pipelines[projectID] = pipe
	s.pipelineMu.Unlock()
	go func() {
		outcome, err := pipe.Run(ctx)
		s.pipelineFinished(projectID, pipe, outcome.Result, err)
	}()
	return pipe
}

// pipelinePassDone refreshes one project's stack cache so the UI picks up a
// freshly written pass artifact (e.g. layers) without waiting for the full
// pipeline. Runs from a retired pipeline are ignored.
func (s *Server) pipelinePassDone(projectID string, pipe *layergen.Pipeline) {
	s.pipelineMu.Lock()
	cur, ok := s.pipelines[projectID]
	s.pipelineMu.Unlock()
	if !ok || cur != pipe {
		return
	}
	_ = pipe.Snapshot()
	s.stackMu.Lock()
	delete(s.stackCache, projectID)
	s.stackMu.Unlock()
}

func (s *Server) pipelineFinished(projectID string, pipe *layergen.Pipeline, res layergen.Result, err error) {
	// A retired pipeline's late completion must not republish artifact
	// paths over the current run's.
	s.pipelineMu.Lock()
	cur, isCurrent := s.pipelines[projectID]
	if isCurrent && cur != pipe {
		s.pipelineMu.Unlock()
		return
	}
	if res.LayersPath != "" || res.FindingsPath != "" {
		art := s.pipelineArtifacts[projectID]
		if res.LayersPath != "" {
			art.LayersPath = res.LayersPath
		}
		if res.SecurityPath != "" {
			art.SecurityPath = res.SecurityPath
		}
		if res.ReviewPath != "" {
			art.ReviewPath = res.ReviewPath
		}
		if res.FindingsPath != "" {
			art.FindingsPath = res.FindingsPath
		}
		s.pipelineArtifacts[projectID] = art
	}
	s.pipelineMu.Unlock()
	s.stackMu.Lock()
	delete(s.stackCache, projectID)
	s.stackMu.Unlock()
}

// pipelineArtifact returns generated artifact paths for a project, if any.
// Falls back to the default artifact dir on disk so a freshly started server
// serves the last completed run's layers instead of an empty stack.
func (s *Server) pipelineArtifact(projectID string) (layergen.Result, bool) {
	s.pipelineMu.Lock()
	art, ok := s.pipelineArtifacts[projectID]
	s.pipelineMu.Unlock()
	if ok && (art.LayersPath != "" || art.FindingsPath != "") {
		return art, true
	}
	project, ok := s.project(projectID)
	if !ok {
		return art, false
	}
	dir := defaultPipelineDir(project.RepoPath)
	if dir == "" {
		return art, false
	}
	cand := layergen.Result{
		LayersPath:   filepath.Join(dir, "layers-output.json"),
		SecurityPath: filepath.Join(dir, "security-output.json"),
		ReviewPath:   filepath.Join(dir, "review-output.json"),
		FindingsPath: filepath.Join(dir, "findings-output.json"),
	}
	if fileExists(cand.LayersPath) || fileExists(cand.FindingsPath) {
		s.pipelineMu.Lock()
		s.pipelineArtifacts[projectID] = cand
		s.pipelineMu.Unlock()
		return cand, true
	}
	return art, false
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func (s *Server) pipelineSnapshot(projectID string) layergen.PipelineStatus {
	s.pipelineMu.Lock()
	pipe, ok := s.pipelines[projectID]
	tmpl := s.pipelineGenOpts
	s.pipelineMu.Unlock()
	if ok {
		snap := pipe.Snapshot()
		if debugPipeline {
			fmt.Fprintf(os.Stderr, "[pipeline-debug] live pipe project=%s overall=%s diffHash=%q\n", projectID, snap.Overall, snap.DiffHash)
		}
		return snap
	}
	// No live run: the persisted state machine (if this repo ever ran one)
	// is the honest answer — it survives restarts and joining processes.
	if project, ok := s.project(projectID); ok {
		state, err := layergen.LoadPersistedState(layergen.DefaultStatePath(project.RepoPath))
		if err == nil {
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

func (s *Server) pipelineFor(w http.ResponseWriter, r *http.Request, projectID string) {
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	snapshot := s.pipelineSnapshot(projectID)
	// Provenance: when the snapshot records the diff it was generated from,
	// compare against the live diff so the UI can say "from a previous run"
	// instead of presenting stale layers as current.
	if current, ok := s.currentDiffHash(r, projectID); ok && snapshot.DiffHash != "" {
		stale := current != snapshot.DiffHash
		snapshot.Stale = &stale
	}
	writeJSON(w, http.StatusOK, snapshot)
}

func (s *Server) pipelineRetryFor(w http.ResponseWriter, r *http.Request, projectID string) {
	project, ok := s.project(projectID)
	if !ok {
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
	case "", "layers", "security", "review":
		from = layergen.PassName(req.Pass)
	default:
		writeError(w, http.StatusBadRequest, errors.New("pass must be layers, security, review, or empty"))
		return
	}

	s.pipelineMu.Lock()
	pipe, ok := s.pipelines[projectID]
	s.pipelineMu.Unlock()
	if !ok {
		// First run: act as the Generate button.
		opts := s.pipelineGenOpts
		opts.RepoPath = project.RepoPath
		opts.BaseRef = s.baseRef
		opts.OutDir = defaultPipelineDir(project.RepoPath)
		pipe = s.StartPipeline(r.Context(), projectID, opts)
		if pipe == nil {
			writeError(w, http.StatusInternalServerError, errors.New("could not start pipeline"))
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "started"})
		return
	}
	if pipe.Running() {
		writeError(w, http.StatusConflict, errors.New("pipeline is already running"))
		return
	}
	go func() {
		outcome, err := pipe.Retry(context.Background(), from)
		s.pipelineFinished(projectID, pipe, outcome.Result, err)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying"})
}

func (s *Server) pipeline(w http.ResponseWriter, r *http.Request) {
	s.pipelineFor(w, r, s.defaultProjectID)
}

func (s *Server) projectPipeline(w http.ResponseWriter, r *http.Request) {
	s.pipelineFor(w, r, r.PathValue("projectID"))
}

func (s *Server) pipelineRetry(w http.ResponseWriter, r *http.Request) {
	s.pipelineRetryFor(w, r, s.defaultProjectID)
}

func (s *Server) projectPipelineRetry(w http.ResponseWriter, r *http.Request) {
	s.pipelineRetryFor(w, r, r.PathValue("projectID"))
}
