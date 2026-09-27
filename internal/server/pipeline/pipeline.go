// Package pipeline reconstructs the pipeline status the UI polls —
// live-pipe snapshot, newest run row, or persisted state machine — plus
// the stale flag, the layers-readiness check and the legacy artifact
// directory around it. The HTTP surface stays in the server package;
// everything server-specific (the run manager, the store, project rows,
// the live diff hash) arrives via injected functions so this package
// never imports the server.
package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// debugPipeline enables per-request branch tracing on the pipeline snapshot
// (stderr). Opt-in via LETSREVIEW_PIPELINE_DEBUG=1.
var debugPipeline = os.Getenv("LETSREVIEW_PIPELINE_DEBUG") == "1"

// Service reconstructs pipeline snapshots and the stale/readiness
// judgments around them. The server wires the dependencies at boot; the
// zero value is not usable.
type Service struct {
	// Live reports the project's in-flight pipeline (nil when idle). The
	// run manager owns admission; see internal/runner.
	Live func(projectID string) *layergen.Pipeline
	// ListRuns reads the project's run rows, newest first.
	ListRuns func(projectID string, n int) ([]store.PipelineRun, error)
	// LatestRunArtifact returns the project's newest run row carrying the
	// given artifact kind, with its content.
	LatestRunArtifact func(projectID, kind string) (store.PipelineRun, []byte, error)
	// Template returns the on-demand pipeline template (harness/model per
	// pass); pending snapshot shapes render from it.
	Template func() layergen.Options
	// RepoPath resolves a project to its checkout path.
	RepoPath func(projectID string) (string, bool)
	// DefaultOutDir resolves the LEGACY shared artifact directory root
	// for a repo.
	DefaultOutDir func(repoPath string) string
	// CurrentDiffHash reports the hash of the live review diff (ok=false
	// when the diff cannot be rendered at all).
	CurrentDiffHash func(ctx context.Context, projectID string) (string, bool)
}

// Snapshot reconstructs the pipeline status the UI polls: the live-pipe
// snapshot, else the newest run row, else the persisted state machine,
// else the pending idle shape.
func (s *Service) Snapshot(projectID string) layergen.PipelineStatus {
	pipe := s.Live(projectID)
	tmpl := s.Template()
	if pipe != nil {
		snap := pipe.Snapshot()
		if debugPipeline {
			fmt.Fprintf(os.Stderr, "[pipeline-debug] live pipe project=%s overall=%s diffHash=%q\n", projectID, snap.Overall, snap.DiffHash)
		}
		return snap
	}
	// No live run: the newest recorded run row is the honest answer — it
	// survives restarts and joining processes.
	if runs, err := s.ListRuns(projectID, 1); err != nil {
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
	if repoPath, ok := s.RepoPath(projectID); ok {
		state, err := layergen.LoadPersistedState(layergen.DefaultStatePath(repoPath))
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

// MarkStale flags the snapshot as generated from a previous run — the UI
// says "from a previous run" instead of presenting stale layers as
// current — when the live diff no longer matches the recorded hash, or
// when HEAD moved (rebase, amend) even though the diff hash survived.
func (s *Service) MarkStale(ctx context.Context, projectID string, snapshot *layergen.PipelineStatus) {
	if current, ok := s.CurrentDiffHash(ctx, projectID); ok && snapshot.DiffHash != "" {
		stale := current != snapshot.DiffHash
		snapshot.Stale = &stale
	}
	if snapshot.Stale == nil || !*snapshot.Stale {
		if repoPath, ok := s.RepoPath(projectID); ok {
			run, _, err := s.LatestRunArtifact(projectID, store.ArtifactLayers)
			if err == nil && run.HeadCommit != "" {
				if head := gitdiff.HeadCommit(ctx, repoPath); head != "" && head != run.HeadCommit {
					stale := true
					snapshot.Stale = &stale
				}
			}
		}
	}
}

// LayersReady reports whether the layers artifact reflects the current
// diff. A static file with no pipeline history counts as ready; a pipeline
// run counts once its layers pass is done for this diff hash. Anything
// else (running, failed, stale) means the grouping is previous-run data.
func (s *Service) LayersReady(projectID, layersPath, diffHash string) bool {
	if layersPath == "" || !fileExists(layersPath) {
		return false
	}
	snap := s.Snapshot(projectID)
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

// StackArtifactDir resolves the LEGACY shared artifact directory for a
// project (pre-DB layout: the four JSONs at the root). Content written
// since QALAMIO-54 lives under runs/<runID>/ and serves from the DB; this
// fallback keeps old dirs and startup replay flags working.
func (s *Service) StackArtifactDir(projectID string) (string, bool) {
	repoPath, ok := s.RepoPath(projectID)
	if !ok {
		return "", false
	}
	dir := s.DefaultOutDir(repoPath)
	if dir == "" {
		return "", false
	}
	if fileExists(filepath.Join(dir, "layers-output.json")) ||
		fileExists(filepath.Join(dir, "findings-output.json")) {
		return dir, true
	}
	return "", false
}

// WirePass converts a stored pass record back into the wire shape.
// The display title rides the row (it belongs to the pass); rows written
// before titles were persisted fall back to the pass registry.
func WirePass(p store.PassState) layergen.PassState {
	title := p.Title
	if title == "" {
		title = layergen.PassName(p.Name).Title()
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
			snap.Passes[i] = WirePass(rec)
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

// normalizePersistedPasses upgrades persisted states missing passes to
// the current five-pass shape: a pending describe inserted after layers,
// then a pending diagrams after layers as well (QALAMIO-55 — diagrams
// left the describe pass). The stored overall is left untouched — a
// completed old run stays completed; the pending rows invite
// regeneration without rewriting history. LayersReady still sees the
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
			Title:  layergen.PassDescribe.Title(),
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
			Title:  layergen.PassDiagrams.Title(),
			Status: layergen.PassPending,
		}
		state.Passes = append(state.Passes[:diagramsIdx:diagramsIdx], append([]layergen.PassState{pending}, state.Passes[diagramsIdx:]...)...)
	}
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}
