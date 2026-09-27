package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// debugPipeline enables per-request branch tracing on the pipeline snapshot
// (stderr). Opt-in via LETSREVIEW_PIPELINE_DEBUG=1.
var debugPipeline = os.Getenv("LETSREVIEW_PIPELINE_DEBUG") == "1"

// This file owns the review-pipeline state machine on the server side. Each
// project gets at most one *layergen.Pipeline (four passes: layers,
// describe, security, review). The pipeline runs in the background —
// started at boot with --generate-layers or on demand through the retry
// endpoint — while the UI polls its snapshot and shows generating/failed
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

// StartPipeline creates the project's pipeline and runs it in the background.
// A second call while a run is in flight is a no-op returning the live pipe.
// An empty review scope (no differences, whitespace-trimmed) starts nothing
// and returns ErrEmptyDiff: callers skip the pipeline instead of failing it.
//
// The caller's ctx is only used for the synchronous setup (scope check,
// diff hash, branch row). The run itself lives on a server-owned context —
// an HTTP request context dies the moment the handler returns, which would
// kill a retry-started pipeline in its first pass. The server cancels runs
// itself via cancelPipelines during graceful shutdown, which is also what
// makes layergen kill the harness process groups.
//
// Every start (and the empty-scope skip) also records a pipeline_runs row —
// this adapter is the only writer; internal/layergen never touches the
// store. The row carries the current harness process pid and the diff hash
// the run reviews.
func (s *Server) StartPipeline(ctx context.Context, projectID string, opts layergen.Options) (*layergen.Pipeline, error) {
	s.pipelineMu.Lock()
	if s.draining {
		s.pipelineMu.Unlock()
		return nil, errors.New("server is shutting down")
	}
	if pipe, ok := s.pipelines[projectID]; ok && pipe.Running() {
		s.pipelineMu.Unlock()
		return pipe, nil
	}
	if len(s.pipelineCancels[projectID]) > 0 {
		// A run is being set up, or a retry is live, for this project.
		// Admitting a second start here would race two state machines over
		// the same artifacts and double-register pipeline_runs rows.
		s.pipelineMu.Unlock()
		return nil, errPipelineStarting
	}
	// Reserve the project's live-run slot under the same lock that ran the
	// checks above: two concurrent first-starts can no longer both pass
	// admission and race the swap below. The reserved context is the one
	// the run will use, so a shutdown landing mid-setup still cancels it.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	entry := &pipelineCancel{fn: cancel}
	s.addPipelineCancelLocked(projectID, entry)
	s.pipelineMu.Unlock()
	fail := func(err error) (*layergen.Pipeline, error) {
		s.releasePipelineCancel(projectID, entry)
		return nil, err
	}
	project, ok := s.project(projectID)
	if !ok {
		return fail(errors.New("project not found"))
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
	empty, err := opts.EmptyScope(ctx)
	if err != nil {
		return fail(err)
	}
	branch := s.upsertBranchRow(ctx, projectID, project.RepoPath)
	if empty {
		s.recordSkippedRun(projectID, branch, opts)
		return fail(layergen.ErrEmptyDiff)
	}

	now := time.Now().UTC()
	diffHash := diffHashFor(ctx, opts)
	rowID, err := s.store.db.CreatePipelineRun(store.PipelineRun{
		RunID:      newID(),
		ProjectID:  projectID,
		BranchID:   branch.ID,
		State:      store.RunRunning,
		PID:        os.Getpid(),
		DiffHash:   diffHash,
		BaseRef:    opts.BaseRef,
		HeadCommit: gitdiff.HeadCommit(ctx, project.RepoPath),
		CreatedAt:  now,
		StartedAt:  &now,
	})
	if err != nil {
		// Persistence never breaks a running review pipeline; the run still
		// has its state.json snapshot on disk.
		Log.Error("record pipeline run", "project", projectID, "err", err)
		rowID = 0
	}

	prevOnPass := opts.OnPass
	var pipe *layergen.Pipeline
	opts.OnPass = func(ps layergen.PassState) {
		s.onPipelinePass(projectID, rowID, pipe, ps, prevOnPass)
		// The layers artifact serves as soon as it lands (onPipelinePass
		// invalidates the stack cache); persist it mid-run exactly when the
		// legacy layout published the file (QALAMIO-54).
		if rowID != 0 && ps.Name == layergen.PassLayers && ps.Status == layergen.PassDone {
			if snap := pipe.Snapshot(); snap.RunID != "" {
				s.persistRunArtifact(rowID, opts.OutDir, snap.RunID, store.ArtifactLayers)
			}
		}
	}
	if rowID != 0 {
		// CI-style pass logs (QALAMIO-52): every harness invocation's
		// stdout appends to the run row. Persistence failures never break
		// the running pass, and the full log streams to SSE subscribers
		// (QALAMIO-57) — full frames, so mid-pass joiners stay consistent.
		opts.OnPassLog = func(pass layergen.PassName, chunk string) {
			if err := s.store.db.AppendPassLog(rowID, string(pass), chunk); err != nil {
				Log.Error("append pass log", "run", rowID, "pass", string(pass), "err", err)
				return
			}
			if rec, err := s.store.db.GetPassLog(rowID, string(pass)); err == nil {
				s.pipelineEvents().publish(projectID, "log", sseLogPayload{Pass: string(pass), Log: rec.Log})
			}
		}
		// Per-invocation input inspector (QALAMIO-65): every invocation's
		// prompt, command line, and staged payloads persist at invocation
		// start, queryable while the pass still runs. No SSE event — the
		// capture is immutable once written, so the UI fetches on demand
		// (and re-polls while the pass runs). Retries reuse this pipeline's
		// callbacks, so retried attempts land under the same run row.
		opts.OnPassInputs = func(pass layergen.PassName, inv layergen.PassInvocation) {
			capture := store.PassInputs{
				Invocation: inv.Invocation,
				Bin:        inv.Bin,
				Args:       inv.Args,
				Dir:        inv.Dir,
				Prompt:     inv.Prompt,
				Files:      make([]store.PassInputFile, len(inv.Files)),
			}
			for i, f := range inv.Files {
				capture.Files[i] = store.PassInputFile{Name: f.Name, Size: f.Size, Truncated: f.Truncated, Content: f.Content}
			}
			if err := s.store.db.AppendPassInputs(rowID, string(pass), capture); err != nil {
				Log.Error("append pass inputs", "run", rowID, "pass", string(pass), "err", err)
			}
		}
	}
	pipe = layergen.NewPipeline(opts)
	s.pipelineMu.Lock()
	s.pipelines[projectID] = pipe
	s.pipelineRowIDs[projectID] = rowID
	s.pipelineMu.Unlock()
	if !s.trackPipelineGoroutine() {
		// The server started draining between the checks above; never let
		// a run outlive shutdown. Finish the row so it cannot linger as a
		// phantom running run.
		s.releasePipelineCancel(projectID, entry)
		s.finishPipelineRun(projectID, rowID, errors.New("server is shutting down"))
		return pipe, errors.New("server is shutting down")
	}
	go func() {
		defer s.pipelineDone()
		outcome, err := pipe.Run(runCtx)
		s.pipelineFinished(projectID, rowID, pipe, outcome.Result, err)
		s.finishPipelineRun(projectID, rowID, err)
		s.ssePublishRunDoneIfCurrent(projectID, pipe, err)
		s.releasePipelineCancel(projectID, entry)
	}()
	return pipe, nil
}

// errPipelineStarting rejects a second concurrent start for one project:
// the first run holds the project's live-run slot. Callers surface it as a
// conflict, not a failure — the run it raced is the one to watch.
var errPipelineStarting = errors.New("pipeline run already starting")

// diffHashFor fingerprints the diff a pipeline is about to review, the same
// way the pipeline's own snapshot identity will.
func diffHashFor(ctx context.Context, opts layergen.Options) string {
	if opts.DiffFile != "" {
		raw, err := os.ReadFile(opts.DiffFile)
		if err != nil {
			return ""
		}
		return layergen.HashDiff(string(raw))
	}
	req := gitdiff.Request{RepoPath: opts.RepoPath, BaseRef: opts.BaseRef}
	if opts.BaseRef != "" {
		req.Mode = gitdiff.ModeRefs
	} else {
		req.Mode = gitdiff.ModeWorking
	}
	raw, err := gitdiff.Raw(ctx, req)
	if err != nil {
		return ""
	}
	return layergen.HashDiff(raw)
}

// onPipelinePass is the adapter's OnPass hook (see StartPipeline): mirrors
// pass state into the run row, appends failure output, fans the transition
// out to SSE, and chains the caller's own hook. It runs on layergen's pass
// goroutines, which can outlive the server — Close does not wait for
// passes — so every store touch must tolerate a closed database (logged
// error) instead of panicking on it.
func (s *Server) onPipelinePass(projectID string, rowID int64, pipe *layergen.Pipeline, ps layergen.PassState, prevOnPass func(layergen.PassState)) {
	// Only the CURRENT pipeline may refresh UI state: a retired run
	// finishing late must never replace what a newer run published.
	s.pipelinePassDone(projectID, pipe)
	s.recordPipelinePasses(rowID, pipe)
	if ps.Error != "" && rowID != 0 {
		if err := s.store.db.AppendPipelineOutput(rowID, ps.Error); err != nil {
			Log.Error("append pipeline output", "err", err)
		}
	}
	s.ssePublishPassIfCurrent(projectID, pipe, ps)
	if prevOnPass != nil {
		prevOnPass(ps)
	}
}

// pipelinePassesMu serializes recordPipelinePasses. Describe, security and
// review complete concurrently; without the lock their read-snapshot-then-
// write cycles interleave and lose updates — the run row would keep a
// finished pass "running" forever, which the restart snapshot
// (runRowStatus) and the SSE replay (sseReplayPasses) both read.
var pipelinePassesMu sync.Mutex

// recordPipelinePasses mirrors the pipeline's current pass states into the
// run row after every pass completion.
func (s *Server) recordPipelinePasses(rowID int64, pipe *layergen.Pipeline) {
	if rowID == 0 || pipe == nil {
		return
	}
	pipelinePassesMu.Lock()
	defer pipelinePassesMu.Unlock()
	passes := pipe.Snapshot().Passes
	rows := make([]store.PassState, len(passes))
	for i, p := range passes {
		rows[i] = storePassState(p)
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return
	}
	if err := s.store.db.SetPipelinePasses(rowID, raw); err != nil {
		Log.Error("record pipeline passes", "err", err)
	}
}

// storePassState converts the layergen pass record into the store's shape
// (identical JSON minus the display title).
func storePassState(p layergen.PassState) store.PassState {
	return store.PassState{
		Name:       string(p.Name),
		Status:     string(p.Status),
		Harness:    p.Harness,
		Model:      p.Model,
		Attempt:    p.Attempt,
		StartedAt:  p.StartedAt,
		FinishedAt: p.FinishedAt,
		DurationMs: p.DurationMs,
		Error:      p.Error,
	}
}

// Durable harness-output bounds. The persisted raw_output keeps the first
// rawOutputHeadBytes and the last rawOutputTailBytes of what the adapter
// captured, with an elision marker between them. layergen's in-memory
// capture (32 MiB) stays intact for parsing; only this bounded form is
// durable, and the store's MaxRawOutputBytes (1 MiB trailing window)
// remains the backstop while a run is still in flight.
const (
	rawOutputHeadBytes = 8 << 10  // 8 KiB
	rawOutputTailBytes = 64 << 10 // 64 KiB
)

// rawOutputElisionMarker is the note stitched between head and tail;
// omitted counts only the bytes this bound elided.
func rawOutputElisionMarker(omitted int) string {
	return fmt.Sprintf("\n[letsreview] output elided: %d bytes omitted\n", omitted)
}

// boundRawOutput caps durable harness output at head + marker + tail.
// Output within the budget passes through unchanged.
func boundRawOutput(full string) string {
	budget := rawOutputHeadBytes + rawOutputTailBytes
	if len(full) <= budget {
		return full
	}
	omitted := len(full) - budget
	return full[:rawOutputHeadBytes] + rawOutputElisionMarker(omitted) + full[len(full)-rawOutputTailBytes:]
}

// finalizeRunOutput rewrites the run's raw_output into the bounded durable
// form (head + elision marker + tail) once, at the terminal write. While a
// run is in flight the store's MaxRawOutputBytes trailing window is the
// only bound; after this write the row never exceeds ~72 KiB again. The
// marker honestly reports what THIS bound elided — for outputs that also
// outgrew the store's 1 MiB in-flight backstop, the store has already
// dropped the head, and the bounded form covers the surviving window.
func (s *Server) finalizeRunOutput(rowID int64) {
	if rowID == 0 {
		return
	}
	var full string
	err := s.store.db.QueryRow(`SELECT raw_output FROM pipeline_runs WHERE id = ?`, rowID).Scan(&full)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			Log.Error("read pipeline output", "run", rowID, "err", err)
		}
		return
	}
	bounded := boundRawOutput(full)
	if bounded == full {
		return
	}
	if _, err := s.store.db.Exec(`UPDATE pipeline_runs SET raw_output = ? WHERE id = ?`, bounded, rowID); err != nil {
		Log.Error("bound pipeline output", "run", rowID, "err", err)
	}
}

// finishPipelineRun moves the run row to its terminal state: errored with
// the (secret-redacted) failure message on pass failure, successful after a
// clean merge. The terminal write also finalizes the durable raw_output
// into the bounded head+marker+tail form and applies the project's run
// retention — the single durable shape choice: nothing is re-bounded while
// the run is in flight (the store's 1 MiB backstop covers that), and the
// bounded form is written once here. Retried completions on an
// already-terminal row are ignored — the row records the first run's
// outcome; the bound and prune are idempotent no-ops then.
func (s *Server) finishPipelineRun(projectID string, rowID int64, runErr error) {
	if rowID == 0 {
		return
	}
	var err error
	if runErr != nil {
		err = s.store.db.UpdatePipelineRunState(rowID, store.RunErrored, store.WithErrorMessage(runErr.Error()))
	} else {
		err = s.store.db.UpdatePipelineRunState(rowID, store.RunSuccessful)
	}
	if err != nil && !errors.Is(err, store.ErrInvalidTransition) {
		Log.Error("finish pipeline run", "run", rowID, "err", err)
	}
	s.finalizeRunOutput(rowID)
	s.pruneRunsForProject(projectID)
}

// recordSkippedRun persists an empty-diff skip as a ready pipeline_runs
// row: the run finished without launching any AI pass. The ready write is a
// terminal write, so it applies the project's run retention too.
func (s *Server) recordSkippedRun(projectID string, branch store.Branch, opts layergen.Options) {
	if branch.ID == 0 {
		return
	}
	if _, err := s.store.db.CreatePipelineRun(store.PipelineRun{
		RunID:     newID(),
		ProjectID: projectID,
		BranchID:  branch.ID,
		State:     store.RunReady,
		BaseRef:   opts.BaseRef,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		Log.Error("record skipped run", "project", projectID, "err", err)
		return
	}
	s.ssePublishSkippedDone(projectID)
	s.pruneRunsForProject(projectID)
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

func (s *Server) pipelineFinished(projectID string, rowID int64, pipe *layergen.Pipeline, res layergen.Result, err error) {
	// A retired pipeline's late completion must not write content over the
	// current run's.
	s.pipelineMu.Lock()
	cur, isCurrent := s.pipelines[projectID]
	s.pipelineMu.Unlock()
	if isCurrent && cur != pipe {
		return
	}
	if res.OutDir != "" && res.RunID != "" {
		// QALAMIO-54: the merged findings artifact persists with its run
		// row; the layers content landed mid-run via OnPass. Re-persist
		// both even on a sibling failure: validated partial outputs are
		// useful and must survive restarts. Missing files are a no-op.
		s.persistRunArtifact(rowID, res.OutDir, res.RunID, store.ArtifactLayers)
		s.persistRunArtifact(rowID, res.OutDir, res.RunID, store.ArtifactFindings)
	}
	s.stackMu.Lock()
	delete(s.stackCache, projectID)
	s.stackMu.Unlock()
}

// persistRunArtifact reads one artifact JSON from the run's private dir
// into the DB. Best effort: a failed store write never breaks a finished
// pass, and a missing file (pass never ran) is the normal no-op case.
func (s *Server) persistRunArtifact(rowID int64, outDir, runID, kind string) {
	if rowID == 0 || outDir == "" || runID == "" {
		return
	}
	s.artifactMu.Lock()
	defer s.artifactMu.Unlock()
	content, err := os.ReadFile(filepath.Join(layergen.RunArtifactDir(outDir, runID), artifactFileName(kind)))
	if err != nil {
		if !os.IsNotExist(err) {
			Log.Error("read run artifact", "run", rowID, "kind", kind, "err", err)
		}
		return
	}
	if err := s.store.db.SetRunArtifact(rowID, kind, content); err != nil {
		Log.Error("persist run artifact", "run", rowID, "kind", kind, "err", err)
	}
}

// artifactFileName maps a store artifact kind to its on-disk JSON name.
func artifactFileName(kind string) string {
	if kind == store.ArtifactFindings {
		return "findings-output.json"
	}
	return "layers-output.json"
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
	case "", "layers", "describe", "security", "review", "diagrams":
		from = layergen.PassName(req.Pass)
	default:
		writeError(w, http.StatusBadRequest, errors.New("pass must be layers, describe, security, review, diagrams, or empty"))
		return
	}

	s.pipelineMu.Lock()
	pipe, ok := s.pipelines[projectID]
	s.pipelineMu.Unlock()
	if !ok {
		// First run: act as the Generate button — unless there is nothing
		// to review, which is a no-op rather than a failure.
		opts := s.pipelineGenOpts
		opts.RepoPath = project.RepoPath
		opts.BaseRef = s.baseRef
		opts.OutDir = defaultPipelineDir(project.RepoPath)
		pipe, err := s.StartPipeline(r.Context(), projectID, opts)
		if errors.Is(err, layergen.ErrEmptyDiff) {
			writeJSON(w, http.StatusOK, map[string]string{"status": "empty", "message": "no differences to review"})
			return
		}
		if errors.Is(err, errPipelineStarting) {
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
		// still needs the whole pipeline idle.
		if pipe.Running() {
			running := "another pass"
			for _, p := range pipe.Snapshot().Passes {
				if p.Status == layergen.PassRunning {
					running = `"` + p.Title + `"`
					break
				}
			}
			writeError(w, http.StatusConflict, fmt.Errorf("retry unavailable while %s is still running", running))
			return
		}
		if !s.runPipelineRetry(projectID, pipe, func(ctx context.Context) (layergen.Outcome, error) {
			return pipe.Retry(ctx, from)
		}) {
			writeError(w, http.StatusServiceUnavailable, errors.New("server is shutting down"))
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying"})
		return
	}
	// Lone-pass retry: exactly one pass re-runs against the run's
	// immutable snapshot, even while a different pass is still running.
	// Only the target pass itself being live rejects the request.
	targetRunning := false
	for _, p := range pipe.Snapshot().Passes {
		if p.Name == from && p.Status == layergen.PassRunning {
			targetRunning = true
			break
		}
	}
	if targetRunning {
		writeError(w, http.StatusConflict, fmt.Errorf("retry unavailable while %q is still running", string(from)))
		return
	}
	if !s.runPipelineRetry(projectID, pipe, func(ctx context.Context) (layergen.Outcome, error) {
		outcome, err := pipe.RetryPass(ctx, from)
		if err != nil && !errors.Is(err, layergen.ErrPassRunning) {
			Log.Error("retry pass", "pass", from, "err", err)
		}
		return outcome, err
	}) {
		writeError(w, http.StatusServiceUnavailable, errors.New("server is shutting down"))
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "retrying", "pass": string(from)})
}

// runPipelineRetry executes a retry on a server-owned cancelable context
// and publishes the result — the same lifecycle as a fresh StartPipeline
// run: graceful shutdown cancels the context (layergen kills the harness
// process group) and waits for the goroutine before the store closes.
// Reports whether the retry was admitted (false while draining).
func (s *Server) runPipelineRetry(projectID string, pipe *layergen.Pipeline, retry func(ctx context.Context) (layergen.Outcome, error)) bool {
	retryCtx, cancel := context.WithCancel(context.Background())
	entry := &pipelineCancel{fn: cancel}
	// One critical section decides admission AND reachability: draining
	// refuses the retry, and the registered entry is what cancelPipelines
	// cancels — no window where a goroutine is tracked but its context is
	// unreachable. The entry joins the project's cancel SET instead of
	// replacing it: a lone-pass retry legitimately runs next to its run's
	// remaining passes, and overwriting the slot would leave the run's own
	// context uncancellable at shutdown.
	s.pipelineMu.Lock()
	if s.draining {
		s.pipelineMu.Unlock()
		cancel()
		return false
	}
	s.pipelineWG.Add(1)
	s.addPipelineCancelLocked(projectID, entry)
	// A retry re-runs against the ORIGINAL run's snapshot without creating
	// a row: its refreshed content persists under that run's row.
	retryRowID := s.pipelineRowIDs[projectID]
	s.pipelineMu.Unlock()
	go func() {
		defer s.pipelineDone()
		outcome, err := retry(retryCtx)
		s.releasePipelineCancel(projectID, entry)
		s.pipelineFinished(projectID, retryRowID, pipe, outcome.Result, err)
		s.ssePublishRetryDoneIfCurrent(projectID, pipe)
	}()
	return true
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
	s.pipelineMu.Lock()
	set := s.pipelineCancels[projectID]
	if len(set) == 0 {
		s.pipelineMu.Unlock()
		writeError(w, http.StatusConflict, errors.New("no pipeline run in progress"))
		return
	}
	for entry := range set {
		entry.fn()
	}
	s.pipelineMu.Unlock()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "stopping"})
}

func (s *Server) projectPipelineRetry(w http.ResponseWriter, r *http.Request) {
	s.pipelineRetryFor(w, r, r.PathValue("projectID"))
}
