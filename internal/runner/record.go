package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// Store is the manager's persistence seam — exactly the run-lifecycle
// methods it needs, nothing more. *store.DB satisfies it.
type Store interface {
	CreatePipelineRun(run store.PipelineRun) (int64, error)
	UpdatePipelineRunState(runRowID int64, newState string, opts ...store.RunStateOption) error
	AppendPipelineOutput(runRowID int64, chunk string) error
	SetPipelinePasses(runRowID int64, passes json.RawMessage) error
	AppendPassLog(runRowID int64, pass, chunk string) error
	GetPassLog(runRowID int64, pass string) (store.PassLog, error)
	AppendPassInputs(runRowID int64, pass string, inv store.PassInputs) error
	SetRunArtifact(runRowID int64, kind string, content []byte) error
	GetRawOutput(runRowID int64) (string, error)
	SetRawOutput(runRowID int64, raw string) error
	UpsertBranch(projectID, name string) (store.Branch, error)
}

// upsertBranchRow registers the repo's current branch row, best-effort: a
// git or store failure returns the zero Branch (callers that strictly need
// the row — run inserts — surface the FK error then).
func (m *Manager) upsertBranchRow(ctx context.Context, projectID, repoPath string) store.Branch {
	name := gitdiff.Branch(ctx, repoPath)
	if name == "" {
		name = "HEAD"
	}
	branch, err := m.deps.Store.UpsertBranch(projectID, name)
	if err != nil {
		m.log.Error("upsert branch", "branch", name, "path", repoPath, "err", err)
		return store.Branch{}
	}
	return branch
}

// diffHashFor fingerprints the diff a pipeline is about to review, the
// same way the pipeline's own snapshot identity will.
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

// newID returns a random hex run id (the row's run_id, distinct from the
// row's integer id). Falls back to a timestamp-derived value if the
// system RNG fails.
func newID() string {
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(bytes[:])
}

// storePassState converts the layergen pass record into the store's shape.
// The display title travels with the row — it belongs to the pass, so
// reconstruction never needs a lookup.
func storePassState(p layergen.PassState) store.PassState {
	return store.PassState{
		Name:       string(p.Name),
		Title:      p.Title,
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

// HandlePass is the pipeline's OnPass adapter: mirrors pass state into the
// run row, appends failure output, fans the transition out to the host,
// and chains the caller's own hook. It runs on layergen's pass goroutines,
// which can outlive the host — shutdown does not wait for passes — so
// every store touch must tolerate a closed database (logged error) instead
// of panicking on it. Exported so tests can drive late callbacks directly.
func (m *Manager) HandlePass(projectID string, rowID int64, pipe *layergen.Pipeline, outDir string, ps layergen.PassState, prevOnPass func(layergen.PassState)) {
	// Describe replaces the initial grouping artifact with hunk summaries.
	// Publish it before invalidating the stack cache, while sibling passes
	// may still be running for a long time on a large diff.
	if rowID != 0 && ps.Status == layergen.PassDone && (ps.Name == layergen.PassLayers || ps.Name == layergen.PassDescribe) {
		if snap := pipe.Snapshot(); snap.RunID != "" {
			m.persistRunArtifact(rowID, outDir, snap.RunID, store.ArtifactLayers)
		}
	}
	// Each findings pass merges its validated output before announcing a
	// terminal state. Publish that merge now so a slow sibling cannot keep
	// diagrams, review, or security results hidden in the UI.
	if rowID != 0 && (ps.Status == layergen.PassDone || ps.Status == layergen.PassFailed) &&
		(ps.Name == layergen.PassSecurity || ps.Name == layergen.PassReview || ps.Name == layergen.PassDiagrams) {
		if snap := pipe.Snapshot(); snap.RunID != "" {
			m.persistRunArtifact(rowID, outDir, snap.RunID, store.ArtifactFindings)
		}
	}
	// Only the CURRENT pipeline may refresh UI state: a retired run
	// finishing late must never replace what a newer run published.
	if m.current(projectID, pipe) {
		_ = pipe.Snapshot()
		if m.deps.OnPassCurrent != nil {
			m.deps.OnPassCurrent(projectID)
		}
	}
	m.recordPasses(rowID, pipe)
	if ps.Error != "" && rowID != 0 {
		if err := m.deps.Store.AppendPipelineOutput(rowID, ps.Error); err != nil {
			m.log.Error("append pipeline output", "err", err)
		}
	}
	if m.current(projectID, pipe) && m.deps.OnPass != nil {
		m.deps.OnPass(projectID, ps)
	}
	if prevOnPass != nil {
		prevOnPass(ps)
	}
}

// onPassLog appends one invocation's stdout chunk to the run row and fans
// the FULL log out to the host. Persistence failures never break the
// running pass.
func (m *Manager) onPassLog(projectID string, rowID int64, pass layergen.PassName, chunk string) {
	if err := m.deps.Store.AppendPassLog(rowID, string(pass), chunk); err != nil {
		m.log.Error("append pass log", "run", rowID, "pass", string(pass), "err", err)
		return
	}
	if rec, err := m.deps.Store.GetPassLog(rowID, string(pass)); err == nil && m.deps.OnLogAppended != nil {
		m.deps.OnLogAppended(projectID, pass, rec.Log)
	}
}

// onPassInputs persists every invocation's prompt, command line, and
// staged payloads at invocation start — queryable while the pass still
// runs.
func (m *Manager) onPassInputs(rowID int64, pass layergen.PassName, inv layergen.PassInvocation) {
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
	if err := m.deps.Store.AppendPassInputs(rowID, string(pass), capture); err != nil {
		m.log.Error("append pass inputs", "run", rowID, "pass", string(pass), "err", err)
	}
}

// RecordPasses mirrors the pipeline's current pass states into the run row
// after every pass completion. Exported so tests can drive late mirrors
// directly.
func (m *Manager) RecordPasses(rowID int64, pipe *layergen.Pipeline) {
	m.recordPasses(rowID, pipe)
}

func (m *Manager) recordPasses(rowID int64, pipe *layergen.Pipeline) {
	if rowID == 0 || pipe == nil {
		return
	}
	m.passMu.Lock()
	defer m.passMu.Unlock()
	passes := pipe.Snapshot().Passes
	rows := make([]store.PassState, len(passes))
	for i, p := range passes {
		rows[i] = storePassState(p)
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return
	}
	if err := m.deps.Store.SetPipelinePasses(rowID, raw); err != nil {
		m.log.Error("record pipeline passes", "err", err)
	}
}

// Durable harness-output bounds. The persisted raw_output keeps the first
// RawOutputHeadBytes and the last RawOutputTailBytes of what the adapter
// captured, with an elision marker between them. layergen's in-memory
// capture (32 MiB) stays intact for parsing; only this bounded form is
// durable, and the store's MaxRawOutputBytes (1 MiB trailing window)
// remains the backstop while a run is still in flight.
const (
	RawOutputHeadBytes = 8 << 10  // 8 KiB
	RawOutputTailBytes = 64 << 10 // 64 KiB
)

// RawOutputElisionMarker is the note stitched between head and tail;
// omitted counts only the bytes this bound elided.
func RawOutputElisionMarker(omitted int) string {
	return fmt.Sprintf("\n[letsreview] output elided: %d bytes omitted\n", omitted)
}

// BoundRawOutput caps durable harness output at head + marker + tail.
// Output within the budget passes through unchanged.
func BoundRawOutput(full string) string {
	budget := RawOutputHeadBytes + RawOutputTailBytes
	if len(full) <= budget {
		return full
	}
	omitted := len(full) - budget
	return full[:RawOutputHeadBytes] + RawOutputElisionMarker(omitted) + full[len(full)-RawOutputTailBytes:]
}

// finalizeRunOutput rewrites the run's raw_output into the bounded durable
// form (head + elision marker + tail) once, at the terminal write. While a
// run is in flight the store's MaxRawOutputBytes trailing window is the
// only bound; after this write the row never exceeds ~72 KiB again. The
// marker honestly reports what THIS bound elided — for outputs that also
// outgrew the store's 1 MiB in-flight backstop, the store has already
// dropped the head, and the bounded form covers the surviving window.
func (m *Manager) finalizeRunOutput(rowID int64) {
	if rowID == 0 {
		return
	}
	full, err := m.deps.Store.GetRawOutput(rowID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			m.log.Error("read pipeline output", "run", rowID, "err", err)
		}
		return
	}
	bounded := BoundRawOutput(full)
	if bounded == full {
		return
	}
	if err := m.deps.Store.SetRawOutput(rowID, bounded); err != nil {
		m.log.Error("bound pipeline output", "run", rowID, "err", err)
	}
}

// FinishPipelineRun moves the run row to its terminal state: errored with
// the (secret-redacted) failure message on pass failure, successful after
// a clean merge. The terminal write also finalizes the durable raw_output
// into the bounded head+marker+tail form and applies the project's run
// retention — the single durable shape choice: nothing is re-bounded while
// the run is in flight (the store's 1 MiB backstop covers that), and the
// bounded form is written once here. Retried completions on an
// already-terminal row are ignored — the row records the first run's
// outcome; the bound and prune are idempotent no-ops then.
//
// Exported because the retention tests exercise the terminal write
// directly; the run lifecycle itself calls it from Start's goroutine.
func (m *Manager) FinishPipelineRun(projectID string, rowID int64, runErr error) {
	m.finishPipelineRun(projectID, rowID, runErr)
}

func (m *Manager) finishPipelineRun(projectID string, rowID int64, runErr error) {
	if rowID == 0 {
		return
	}
	var err error
	if runErr != nil {
		err = m.deps.Store.UpdatePipelineRunState(rowID, store.RunErrored, store.WithErrorMessage(runErr.Error()))
	} else {
		err = m.deps.Store.UpdatePipelineRunState(rowID, store.RunSuccessful)
	}
	if err != nil && !errors.Is(err, store.ErrInvalidTransition) {
		m.log.Error("finish pipeline run", "run", rowID, "err", err)
	}
	m.finalizeRunOutput(rowID)
	if m.deps.Prune != nil {
		m.deps.Prune(projectID)
	}
}

// RecordSkippedRun persists an empty-diff skip as a ready pipeline_runs
// row: the run finished without launching any AI pass. The ready write is
// a terminal write, so it applies the project's run retention too.
//
// Exported because the retention tests exercise the skip write directly;
// the run lifecycle itself calls it from Start's empty-scope path.
func (m *Manager) RecordSkippedRun(projectID string, branch store.Branch, opts layergen.Options) {
	m.recordSkippedRun(projectID, branch, opts)
}

func (m *Manager) recordSkippedRun(projectID string, branch store.Branch, opts layergen.Options) {
	if branch.ID == 0 {
		return
	}
	if _, err := m.deps.Store.CreatePipelineRun(store.PipelineRun{
		RunID:     newID(),
		ProjectID: projectID,
		BranchID:  branch.ID,
		State:     store.RunReady,
		BaseRef:   opts.BaseRef,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		m.log.Error("record skipped run", "project", projectID, "err", err)
		return
	}
	if m.deps.OnSkipped != nil {
		m.deps.OnSkipped(projectID)
	}
	if m.deps.Prune != nil {
		m.deps.Prune(projectID)
	}
}

// pipelineFinished runs when a run's (or retry's) goroutine returns. A
// retired pipeline's late completion must not write content over the
// current run's, so the guard returns early only when a NEWER run has
// replaced this one in the map (entries are never removed, so a missing
// entry cannot happen).
func (m *Manager) pipelineFinished(projectID string, rowID int64, pipe *layergen.Pipeline, res layergen.Result, err error) {
	m.mu.Lock()
	cur, isCurrent := m.pipes[projectID]
	m.mu.Unlock()
	if isCurrent && cur != pipe {
		return
	}
	if res.OutDir != "" && res.RunID != "" {
		// QALAMIO-54: the merged findings artifact persists with its run
		// row; the layers content landed mid-run via OnPass. Re-persist
		// both even on a sibling failure: validated partial outputs are
		// useful and must survive restarts. Missing files are a no-op.
		m.persistRunArtifact(rowID, res.OutDir, res.RunID, store.ArtifactLayers)
		m.persistRunArtifact(rowID, res.OutDir, res.RunID, store.ArtifactFindings)
	}
	if m.deps.OnPassCurrent != nil {
		m.deps.OnPassCurrent(projectID)
	}
}

// persistRunArtifact reads one artifact JSON from the run's private dir
// into the DB. Best effort: a failed store write never breaks a finished
// pass, and a missing file (pass never ran) is the normal no-op case.
//
// Exported because the artifact-ordering test exercises the file-read/
// DB-write serialization directly; the run lifecycle calls it from the
// pass and finish paths.
func (m *Manager) PersistRunArtifact(rowID int64, outDir, runID, kind string) {
	m.persistRunArtifact(rowID, outDir, runID, kind)
}

func (m *Manager) persistRunArtifact(rowID int64, outDir, runID, kind string) {
	if rowID == 0 || outDir == "" || runID == "" {
		return
	}
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	content, err := os.ReadFile(filepath.Join(layergen.RunArtifactDir(outDir, runID), artifactFileName(kind)))
	if err != nil {
		if !os.IsNotExist(err) {
			m.log.Error("read run artifact", "run", rowID, "kind", kind, "err", err)
		}
		return
	}
	if err := m.deps.Store.SetRunArtifact(rowID, kind, content); err != nil {
		m.log.Error("persist run artifact", "run", rowID, "kind", kind, "err", err)
	}
}

// artifactFileName maps a store artifact kind to its on-disk JSON name.
func artifactFileName(kind string) string {
	if kind == store.ArtifactFindings {
		return "findings-output.json"
	}
	return "layers-output.json"
}
