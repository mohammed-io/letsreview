package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

func TestNormalizePersistedPassesInsertsDescribeAndDiagrams(t *testing.T) {
	state := &layergen.PersistedState{
		Overall: layergen.PassDone,
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Title: "Security analysis", Status: layergen.PassDone},
			{Name: layergen.PassReview, Title: "Code review", Status: layergen.PassDone},
		},
	}
	normalizePersistedPasses(state)
	if len(state.Passes) != 5 {
		t.Fatalf("expected 5 passes after normalization, got %d", len(state.Passes))
	}
	if state.Passes[1].Name != layergen.PassDescribe || state.Passes[1].Status != layergen.PassPending {
		t.Fatalf("describe should be pending at index 1, got %+v", state.Passes[1])
	}
	if state.Passes[2].Name != layergen.PassDiagrams || state.Passes[2].Status != layergen.PassPending {
		t.Fatalf("diagrams should be pending at index 2, got %+v", state.Passes[2])
	}
	// History is not rewritten: a completed old run stays completed, with
	// the pending rows inviting regeneration.
	if state.Overall != layergen.PassDone {
		t.Fatalf("done pre-split state should stay done, got %s", state.Overall)
	}
	// Failed states keep their overall.
	failed := &layergen.PersistedState{
		Overall: layergen.PassFailed,
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Status: layergen.PassFailed},
			{Name: layergen.PassReview, Status: layergen.PassPending},
		},
	}
	normalizePersistedPasses(failed)
	if failed.Overall != layergen.PassFailed || len(failed.Passes) != 5 {
		t.Fatalf("failed state should keep overall with 5 passes, got %+v", failed)
	}
	// The four-pass era (describe present, diagrams still riding it)
	// grows only the pending diagrams row.
	withDescribe := &layergen.PersistedState{
		Overall: layergen.PassDone,
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Status: layergen.PassDone},
			{Name: layergen.PassDescribe, Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Status: layergen.PassDone},
			{Name: layergen.PassReview, Status: layergen.PassDone},
		},
	}
	normalizePersistedPasses(withDescribe)
	if len(withDescribe.Passes) != 5 || withDescribe.Overall != layergen.PassDone {
		t.Fatalf("four-pass states gain only the diagrams row: %+v", withDescribe)
	}
	if withDescribe.Passes[2].Name != layergen.PassDiagrams || withDescribe.Passes[2].Status != layergen.PassPending {
		t.Fatalf("diagrams should be pending at index 2, got %+v", withDescribe.Passes[2])
	}
	// A current five-pass state is untouched.
	current := &layergen.PersistedState{
		Overall: layergen.PassDone,
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Status: layergen.PassDone},
			{Name: layergen.PassDescribe, Status: layergen.PassDone},
			{Name: layergen.PassDiagrams, Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Status: layergen.PassDone},
			{Name: layergen.PassReview, Status: layergen.PassDone},
		},
	}
	normalizePersistedPasses(current)
	if len(current.Passes) != 5 || current.Overall != layergen.PassDone {
		t.Fatalf("current states must be untouched: %+v", current)
	}
}

// fakeService builds a Service whose every dependency is a no-op: no live
// pipe, no run rows, no artifacts, no repo. Tests override the seams they
// exercise.
func fakeService() *Service {
	return &Service{
		Live:     func(string) *layergen.Pipeline { return nil },
		ListRuns: func(string, int) ([]store.PipelineRun, error) { return nil, nil },
		LatestRunArtifact: func(string, string) (store.PipelineRun, []byte, error) {
			return store.PipelineRun{}, nil, store.ErrNotFound
		},
		Template:        func() layergen.Options { return layergen.Options{Model: "tmpl-model"} },
		RepoPath:        func(string) (string, bool) { return "", false },
		DefaultOutDir:   func(string) string { return "" },
		CurrentDiffHash: func(context.Context, string) (string, bool) { return "", false },
	}
}

// TestSnapshotPrefersLivePipe pins the first link of the fallback chain:
// while a pipeline is live, its snapshot is the answer and the store is
// never read.
func TestSnapshotPrefersLivePipe(t *testing.T) {
	svc := fakeService()
	svc.Live = func(string) *layergen.Pipeline {
		// Nothing attempted: the idle pending shape, with the live
		// template's model (not the snapshot template's).
		return layergen.NewPipeline(layergen.Options{Model: "live-model"})
	}
	rowsRead := 0
	svc.ListRuns = func(string, int) ([]store.PipelineRun, error) {
		rowsRead++
		return nil, nil
	}
	snap := svc.Snapshot("p1")
	if snap.Overall != layergen.PassIdle {
		t.Fatalf("fresh live pipe should snapshot idle, got %s", snap.Overall)
	}
	if len(snap.Passes) != 5 {
		t.Fatalf("expected the five-pass shape, got %d passes", len(snap.Passes))
	}
	if snap.Passes[0].Model == "tmpl-model" {
		t.Fatal("snapshot must come from the live pipe, not the template")
	}
	if rowsRead != 0 {
		t.Fatal("run rows must not be read while a pipe is live")
	}
}

// TestSnapshotFallsBackToRunRow pins the second link: with no live pipe,
// the newest run row is the honest answer — recorded passes overlay the
// pending shape, and row identity (diff hash, run id, updated-at) rides
// through.
func TestSnapshotFallsBackToRunRow(t *testing.T) {
	svc := fakeService()
	started := time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC)
	svc.ListRuns = func(projectID string, n int) ([]store.PipelineRun, error) {
		if projectID != "p1" || n != 1 {
			t.Errorf("ListRuns(%q, %d), want (p1, 1)", projectID, n)
		}
		return []store.PipelineRun{{
			RunID:     "run-1",
			State:     store.RunRunning,
			DiffHash:  "rowhash",
			Passes:    json.RawMessage(`[{"name":"layers","title":"Layering row","status":"done","model":"row-model"}]`),
			CreatedAt: started.Add(-time.Minute),
			StartedAt: &started,
		}}, nil
	}
	snap := svc.Snapshot("p1")
	if snap.Overall != layergen.PassRunning {
		t.Fatalf("running row should read as running, got %s", snap.Overall)
	}
	if snap.DiffHash != "rowhash" || snap.RunID != "run-1" {
		t.Fatalf("row identity lost: %+v", snap)
	}
	if !snap.UpdatedAt.Equal(started) {
		t.Fatalf("updated-at should ride the started-at stamp, got %v", snap.UpdatedAt)
	}
	var layers, describe *layergen.PassState
	for i := range snap.Passes {
		switch snap.Passes[i].Name {
		case layergen.PassLayers:
			layers = &snap.Passes[i]
		case layergen.PassDescribe:
			describe = &snap.Passes[i]
		}
	}
	if layers == nil || layers.Title != "Layering row" || layers.Status != layergen.PassDone || layers.Model != "row-model" {
		t.Fatalf("recorded layers pass not overlaid: %+v", layers)
	}
	if describe == nil || describe.Status != layergen.PassPending || describe.Model != "tmpl-model" {
		t.Fatalf("unrecorded pass must stay pending on the template: %+v", describe)
	}
}

// TestSnapshotSkipsReadyRowForPersistedState pins the ready-row skip: a
// row that finished without an AI run (empty-diff skip) reports false, so
// the persisted state machine is the honest answer. The persisted passes
// also normalize up to the current five-pass shape.
func TestSnapshotSkipsReadyRowForPersistedState(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := layergen.PersistedState{
		UpdatedAt: time.Date(2026, 9, 26, 8, 0, 0, 0, time.UTC),
		Overall:   layergen.PassDone,
		DiffHash:  "persisted-hash",
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Title: "Security analysis", Status: layergen.PassDone},
			{Name: layergen.PassReview, Title: "Code review", Status: layergen.PassDone},
		},
	}
	if err := layergen.SavePersistedState(layergen.DefaultStatePath(repo), state); err != nil {
		t.Fatalf("save persisted state: %v", err)
	}
	svc := fakeService()
	svc.RepoPath = func(string) (string, bool) { return repo, true }
	svc.ListRuns = func(string, int) ([]store.PipelineRun, error) {
		return []store.PipelineRun{{RunID: "run-0", State: store.RunReady}}, nil
	}
	snap := svc.Snapshot("p1")
	if snap.Overall != layergen.PassDone || snap.DiffHash != "persisted-hash" {
		t.Fatalf("ready row must fall through to the persisted state, got %+v", snap)
	}
	if len(snap.Passes) != 5 {
		t.Fatalf("persisted passes should normalize to five, got %d", len(snap.Passes))
	}
}

// TestSnapshotIdleWhenNothingRecorded pins the end of the chain: no live
// pipe, no rows (or a failing read), no persisted state — the pending
// template shape keeps the UI at "not generated yet" instead of erroring.
func TestSnapshotIdleWhenNothingRecorded(t *testing.T) {
	svc := fakeService()
	snap := svc.Snapshot("p1")
	if snap.Overall != layergen.PassIdle || len(snap.Passes) != 5 {
		t.Fatalf("no history should read as the idle pending shape, got %s with %d passes", snap.Overall, len(snap.Passes))
	}
	if snap.Passes[0].Model != "tmpl-model" {
		t.Fatalf("pending shape should resolve harness/model from the template, got %+v", snap.Passes[0])
	}
	// A failing rows read falls through the same way.
	svc.ListRuns = func(string, int) ([]store.PipelineRun, error) { return nil, errors.New("db gone") }
	if snap := svc.Snapshot("p1"); snap.Overall != layergen.PassIdle {
		t.Fatalf("failing rows read should fall through to idle, got %s", snap.Overall)
	}
}

// TestMarkStaleDiffHashMismatch pins the provenance flag: a snapshot that
// records the diff it was generated from is flagged stale exactly when the
// live diff hash differs; a matching hash flags false (not absent), and a
// render failure leaves the flag unset.
func TestMarkStaleDiffHashMismatch(t *testing.T) {
	svc := fakeService()
	svc.CurrentDiffHash = func(context.Context, string) (string, bool) { return "new", true }

	snap := layergen.PipelineStatus{DiffHash: "old"}
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale == nil || !*snap.Stale {
		t.Fatalf("changed diff hash must flag stale, got %+v", snap.Stale)
	}

	snap = layergen.PipelineStatus{DiffHash: "same"}
	svc.CurrentDiffHash = func(context.Context, string) (string, bool) { return "same", true }
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale == nil || *snap.Stale {
		t.Fatalf("matching diff hash must flag fresh (false), got %+v", snap.Stale)
	}

	snap = layergen.PipelineStatus{DiffHash: "old"}
	svc.CurrentDiffHash = func(context.Context, string) (string, bool) { return "", false }
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale != nil {
		t.Fatalf("unrenderable diff must leave the flag unset, got %+v", snap.Stale)
	}

	// No recorded hash: nothing to compare, flag stays unset.
	snap = layergen.PipelineStatus{}
	svc.CurrentDiffHash = func(context.Context, string) (string, bool) { return "new", true }
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale != nil {
		t.Fatalf("snapshot without a diff hash must stay unflagged, got %+v", snap.Stale)
	}
}

// gitRepo creates a throwaway git repository with one commit and returns
// its path plus the commit sha.
func gitRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "f.txt")
	run("commit", "-m", "initial")
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return dir, strings.TrimSpace(string(out))
}

// TestMarkStaleHeadCommitMismatch pins the HEAD-provenance check: a moved
// HEAD (rebase, amend) invalidates the snapshot even when the diff hash
// survived; a matching HEAD stays fresh, and no recorded commit means no
// judgment.
func TestMarkStaleHeadCommitMismatch(t *testing.T) {
	repo, head := gitRepo(t)

	// Diff render fails, so only the HEAD check can flag.
	svc := fakeService()
	svc.RepoPath = func(string) (string, bool) { return repo, true }
	svc.CurrentDiffHash = func(context.Context, string) (string, bool) { return "", false }

	snap := layergen.PipelineStatus{DiffHash: "h"}
	svc.LatestRunArtifact = func(string, string) (store.PipelineRun, []byte, error) {
		return store.PipelineRun{HeadCommit: "moved-on"}, nil, nil
	}
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale == nil || !*snap.Stale {
		t.Fatalf("moved HEAD must flag stale, got %+v", snap.Stale)
	}

	snap = layergen.PipelineStatus{DiffHash: "h"}
	svc.LatestRunArtifact = func(string, string) (store.PipelineRun, []byte, error) {
		return store.PipelineRun{HeadCommit: head}, nil, nil
	}
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale != nil {
		t.Fatalf("matching HEAD must stay unflagged, got %+v", snap.Stale)
	}

	snap = layergen.PipelineStatus{DiffHash: "h"}
	svc.LatestRunArtifact = func(string, string) (store.PipelineRun, []byte, error) {
		return store.PipelineRun{}, nil, errors.New("no content")
	}
	svc.MarkStale(context.Background(), "p1", &snap)
	if snap.Stale != nil {
		t.Fatalf("artifact read failure must stay unflagged, got %+v", snap.Stale)
	}
}

// TestLayersReady pins the readiness judgment for the stack builder: a
// static file with no pipeline history is ready; a run counts once its
// layers pass is done for this diff hash; anything else is previous-run
// data.
func TestLayersReady(t *testing.T) {
	layersFile := filepath.Join(t.TempDir(), "layers-output.json")
	if err := os.WriteFile(layersFile, []byte(`{"layers":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("no file", func(t *testing.T) {
		svc := fakeService()
		if svc.LayersReady("p1", "", "h") {
			t.Fatal("empty path is never ready")
		}
		if svc.LayersReady("p1", filepath.Join(t.TempDir(), "missing.json"), "h") {
			t.Fatal("missing file is never ready")
		}
	})

	t.Run("no pipeline history", func(t *testing.T) {
		svc := fakeService()
		if !svc.LayersReady("p1", layersFile, "h") {
			t.Fatal("static file with no pipeline history counts as ready")
		}
	})

	// runningRow builds a newest-row service: a running run whose
	// recorded passes and diff hash the test picks.
	runningRow := func(passes string, diffHash string) *Service {
		svc := fakeService()
		svc.ListRuns = func(string, int) ([]store.PipelineRun, error) {
			return []store.PipelineRun{{
				RunID:    "run-1",
				State:    store.RunRunning,
				DiffHash: diffHash,
				Passes:   json.RawMessage(passes),
			}}, nil
		}
		return svc
	}

	t.Run("layers done for this diff", func(t *testing.T) {
		svc := runningRow(`[{"name":"layers","status":"done"}]`, "h")
		if !svc.LayersReady("p1", layersFile, "h") {
			t.Fatal("done layers pass for this diff hash is ready")
		}
	})
	t.Run("different diff", func(t *testing.T) {
		svc := runningRow(`[{"name":"layers","status":"done"}]`, "previous")
		if svc.LayersReady("p1", layersFile, "h") {
			t.Fatal("a run for another diff hash is previous-run data")
		}
	})
	t.Run("layers still running", func(t *testing.T) {
		svc := runningRow(`[]`, "h")
		if svc.LayersReady("p1", layersFile, "h") {
			t.Fatal("a run without a done layers pass is not ready")
		}
	})
	t.Run("failed run with done layers", func(t *testing.T) {
		svc := fakeService()
		svc.ListRuns = func(string, int) ([]store.PipelineRun, error) {
			return []store.PipelineRun{{
				RunID:    "run-1",
				State:    store.RunErrored,
				DiffHash: "h",
				Passes:   json.RawMessage(`[{"name":"layers","status":"done"},{"name":"review","status":"failed"}]`),
			}}, nil
		}
		if !svc.LayersReady("p1", layersFile, "h") {
			t.Fatal("a failed sibling must not unready a done layers pass for this diff")
		}
	})
}

// TestStackArtifactDir pins the legacy directory fallback: it exists only
// when the project resolves and the pre-DB artifact root carries one of
// the shared JSONs.
func TestStackArtifactDir(t *testing.T) {
	if _, ok := fakeService().StackArtifactDir("p1"); ok {
		t.Fatal("unknown project has no legacy dir")
	}

	svc := fakeService()
	svc.RepoPath = func(string) (string, bool) { return "/repo", true }
	svc.DefaultOutDir = func(string) string { return "" }
	if _, ok := svc.StackArtifactDir("p1"); ok {
		t.Fatal("empty legacy root has no dir")
	}

	dir := t.TempDir()
	svc.DefaultOutDir = func(string) string { return dir }
	if _, ok := svc.StackArtifactDir("p1"); ok {
		t.Fatal("a legacy root without artifact JSONs does not count")
	}

	if err := os.WriteFile(filepath.Join(dir, "layers-output.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := svc.StackArtifactDir("p1")
	if !ok || got != dir {
		t.Fatalf("layers-output.json should resolve the legacy dir, got %q %v", got, ok)
	}

	findingsOnly := t.TempDir()
	if err := os.WriteFile(filepath.Join(findingsOnly, "findings-output.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.DefaultOutDir = func(string) string { return findingsOnly }
	if _, ok := svc.StackArtifactDir("p1"); !ok {
		t.Fatal("findings-output.json alone should resolve the legacy dir")
	}
}
