package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// Canned pass payloads (same shapes the server tests' fakes emit; the
// response parser accepts bare JSON).
const (
	layersBody    = `{"layers":[{"title":"Pipe layer","description":"d","files":[{"id":"file-1"}]}]}`
	describeBody  = `{"files":[{"id":"file-1","summary":"s","summaries":[{"lines":[1,2],"severity":"low","text":"t"}]}],"summary":"Pipe changes. Nothing risky."}`
	emptyPassBody = `{"schemaVersion":2,"candidates":[],"empty":true}`
	emptyDiagrams = `{"diagrams":[],"empty":true}`
)

type fakeRunner struct{ body string }

func (f fakeRunner) Run(context.Context, string) (string, error) { return f.body, nil }

// gatedRunner blocks its pass until the gate closes, so tests control the
// transition order precisely.
type gatedRunner struct {
	gate chan struct{}
	body string
}

func newGated(body string) *gatedRunner { return &gatedRunner{gate: make(chan struct{}), body: body} }

func (g *gatedRunner) Run(ctx context.Context, _ string) (string, error) {
	select {
	case <-g.gate:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return g.body, nil
}

func instantExec() map[layergen.PassName]layergen.AgentRunner {
	return map[layergen.PassName]layergen.AgentRunner{
		layergen.PassLayers:   fakeRunner{layersBody},
		layergen.PassDescribe: fakeRunner{describeBody},
		layergen.PassSecurity: fakeRunner{emptyPassBody},
		layergen.PassReview:   fakeRunner{emptyPassBody},
		layergen.PassDiagrams: fakeRunner{emptyDiagrams},
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// makeMiniRepo builds the same repo shape the server tests use: a base
// commit of main.go plus an uncommitted working-tree change, so the
// working diff carries the file the canned pass bodies reference.
func makeMiniRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "main.go")
	runGit(t, dir, "commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\nfunc added() bool { return true }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// harness is a manager over a throwaway store seeded with one project
// backed by a real mini repo, so the scope check sees the working diff the
// canned pass bodies match. Callbacks append to an ordered event log.
type harness struct {
	m    *Manager
	db   *store.DB
	pid  string
	repo string
	ev   []string
	evMu sync.Mutex
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	repo := makeMiniRepo(t)
	pid, _, err := db.UpsertProject(repo, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	h := &harness{db: db, pid: pid, repo: repo}
	h.m = NewManager(Deps{
		Store: db,
		Prune: func(projectID string) { h.evAppend("prune:" + projectID) },
		Project: func(projectID string) (string, bool) {
			if projectID == pid {
				return repo, true
			}
			return "", false
		},
		DefaultOutDir: func(string) string { return filepath.Join(t.TempDir(), "legacy") },
		OnPassCurrent: func(projectID string) { h.evAppend("evict:" + projectID) },
		OnPass:        func(projectID string, ps layergen.PassState) { h.evAppend("pass:" + string(ps.Name)) },
		OnLogAppended: func(projectID string, pass layergen.PassName, _ string) { h.evAppend("log:" + string(pass)) },
		OnRunDone:     func(projectID string, err error) { h.evAppend("rundone") },
		OnRetryDone:   func(projectID string) { h.evAppend("retrydone") },
		OnSkipped:     func(projectID string) { h.evAppend("skipped") },
	})
	return h
}

func (h *harness) evAppend(ev string) {
	h.evMu.Lock()
	defer h.evMu.Unlock()
	h.ev = append(h.ev, ev)
}

func (h *harness) events() []string {
	h.evMu.Lock()
	defer h.evMu.Unlock()
	return append([]string(nil), h.ev...)
}

// start runs Start with the given exec map (or instant fakes when nil).
func (h *harness) start(t *testing.T, exec map[layergen.PassName]layergen.AgentRunner) (StartResult, error) {
	t.Helper()
	if exec == nil {
		exec = instantExec()
	}
	return h.m.Start(context.Background(), StartSpec{
		ProjectID: h.pid,
		Harness: layergen.Options{
			OutDir: t.TempDir(),
			Exec:   exec,
		},
	})
}

// latestRun returns the project's newest run row.
func (h *harness) latestRun(t *testing.T) store.PipelineRun {
	t.Helper()
	runs, err := h.db.ListRuns(h.pid, 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("list runs: %v (%d rows)", err, len(runs))
	}
	return runs[0]
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestStartAdmitsOneLiveRunPerProject pins the admission rule: a second
// start while the first is in flight returns the SAME live pipe and never
// registers a second run row. The gate keeps a pass running so the second
// start cannot land in the between-passes window (where refusal with
// ErrAlreadyStarting is the correct outcome — see the white-box test).
func TestStartAdmitsOneLiveRunPerProject(t *testing.T) {
	h := newHarness(t)
	gate := newGated(layersBody)
	exec := instantExec()
	exec[layergen.PassLayers] = gate

	res, err := h.start(t, exec)
	if err != nil {
		t.Fatalf("first start: %v", err)
	}
	waitFor(t, 15*time.Second, "layers pass running", func() bool {
		return res.Pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	again, err := h.start(t, exec)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if again.Pipe != res.Pipe {
		t.Fatal("second start must return the live pipe, not a new one")
	}
	close(gate.gate)
	waitFor(t, 15*time.Second, "run to finish", func() bool {
		return h.latestRun(t).State == store.RunSuccessful
	})
	if rows, err := h.db.ListRuns(h.pid, 0); err != nil || len(rows) != 1 {
		t.Fatalf("run rows = %d err %v, want exactly 1", len(rows), err)
	}
	if h.m.Running(h.pid) {
		t.Fatal("pipeline still running after completion")
	}
}

func TestDescribeSummariesPersistWhileSiblingPassRuns(t *testing.T) {
	h := newHarness(t)
	gate := newGated(emptyPassBody)
	exec := instantExec()
	exec[layergen.PassSecurity] = gate
	res, err := h.start(t, exec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(gate.gate)
		waitFor(t, 15*time.Second, "run to finish", func() bool {
			return h.latestRun(t).State == store.RunSuccessful
		})
	}()
	waitFor(t, 15*time.Second, "describe artifact before security completes", func() bool {
		passes := res.Pipe.Snapshot().Passes
		describeDone, securityRunning := false, false
		for _, ps := range passes {
			if ps.Name == layergen.PassDescribe && ps.Status == layergen.PassDone {
				describeDone = true
			}
			if ps.Name == layergen.PassSecurity && ps.Status == layergen.PassRunning {
				securityRunning = true
			}
		}
		if !describeDone || !securityRunning {
			return false
		}
		_, content, err := h.db.LatestRunArtifact(h.pid, store.ArtifactLayers)
		return err == nil && strings.Contains(string(content), `"hunkSummaries"`)
	})
}

func TestFindingsPersistWhileSiblingPassRuns(t *testing.T) {
	h := newHarness(t)
	gate := newGated(emptyPassBody)
	exec := instantExec()
	exec[layergen.PassSecurity] = gate
	res, err := h.start(t, exec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		close(gate.gate)
		waitFor(t, 15*time.Second, "run to finish", func() bool {
			return h.latestRun(t).State == store.RunSuccessful
		})
	}()
	waitFor(t, 15*time.Second, "findings artifact before security completes", func() bool {
		var diagramsDone, securityRunning bool
		for _, ps := range res.Pipe.Snapshot().Passes {
			if ps.Name == layergen.PassDiagrams && ps.Status == layergen.PassDone {
				diagramsDone = true
			}
			if ps.Name == layergen.PassSecurity && ps.Status == layergen.PassRunning {
				securityRunning = true
			}
		}
		if !diagramsDone || !securityRunning {
			return false
		}
		_, content, err := h.db.LatestRunArtifact(h.pid, store.ArtifactFindings)
		return err == nil && strings.Contains(string(content), `"diagrams"`)
	})
}

// TestStartWhileSettingUpRejected pins the errPipelineStarting edge: a
// start racing a setup that already reserved the project's slot (here a
// live cancel entry with an idle pipe) is refused.
func TestStartWhileSettingUpRejected(t *testing.T) {
	h := newHarness(t)
	entry := &cancelEntry{fn: func() {}}
	h.m.mu.Lock()
	h.m.addCancelLocked(h.pid, entry)
	h.m.mu.Unlock()
	defer h.m.releaseCancel(h.pid, entry)

	if _, err := h.start(t, nil); !errors.Is(err, ErrAlreadyStarting) {
		t.Fatalf("err = %v, want ErrAlreadyStarting", err)
	}
}

// TestStartRefusedWhileDraining pins the shutdown gate: after CancelAll,
// starts are refused and Wait returns immediately.
func TestStartRefusedWhileDraining(t *testing.T) {
	h := newHarness(t)
	h.m.CancelAll()
	if _, err := h.start(t, nil); !errors.Is(err, ErrDraining) {
		t.Fatalf("err = %v, want ErrDraining", err)
	}
	done := make(chan struct{})
	go func() { h.m.Wait(5 * time.Second); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return for an idle manager")
	}
	if _, err := h.start(t, nil); !errors.Is(err, ErrDraining) {
		t.Fatalf("err = %v, want ErrDraining", err)
	}
}

// TestStartOnUnknownProjectFails pins the project-not-found error (and
// that no run row or cancel entry leaks from the failed setup).
func TestStartOnUnknownProjectFails(t *testing.T) {
	h := newHarness(t)
	_, err := h.m.Start(context.Background(), StartSpec{ProjectID: "ghost"})
	if !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("err = %v, want ErrProjectNotFound", err)
	}
	if got := h.m.CancelProjects(); got != 0 {
		t.Fatalf("cancel entries leaked from failed setup: %d", got)
	}
}

// TestRetryWholePipeRejectedWhilePassRunning pins the whole-pipe idle
// check: the conflict names the running pass's display title.
func TestRetryWholePipeRejectedWhilePassRunning(t *testing.T) {
	h := newHarness(t)
	gate := newGated(layersBody)
	exec := instantExec()
	exec[layergen.PassLayers] = gate

	res, err := h.start(t, exec)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "layers pass running", func() bool {
		return res.Pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	err = h.m.RetryFrom(context.Background(), h.pid)
	var busy *PassBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("err = %v, want *PassBusyError", err)
	}
	if busy.Error() != `retry unavailable while "Layering" is still running` {
		t.Fatalf("busy message = %q", busy.Error())
	}
	close(gate.gate)
	waitFor(t, 15*time.Second, "run to finish", func() bool {
		return h.latestRun(t).State == store.RunSuccessful
	})
	// Idle again: the retry is admitted and its completion event fires.
	if err := h.m.RetryFrom(context.Background(), h.pid); err != nil {
		t.Fatalf("retry from idle: %v", err)
	}
	waitFor(t, 15*time.Second, "retry done event", func() bool {
		for _, ev := range h.events() {
			if ev == "retrydone" {
				return true
			}
		}
		return false
	})
	h.m.Wait(5 * time.Second)
}

// TestRetryPassTargetRunningRejected pins the lone-pass rule: only the
// target pass itself being live rejects; a sibling pass may be retried
// next to the running one.
func TestRetryPassTargetRunningRejected(t *testing.T) {
	h := newHarness(t)
	gate := newGated(layersBody)
	exec := instantExec()
	exec[layergen.PassLayers] = gate

	res, err := h.start(t, exec)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "layers pass running", func() bool {
		return res.Pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	err = h.m.RetryPass(context.Background(), h.pid, layergen.PassLayers)
	var busy *TargetPassBusyError
	if !errors.As(err, &busy) {
		t.Fatalf("err = %v, want *TargetPassBusyError", err)
	}
	if busy.Error() != `retry unavailable while "layers" is still running` {
		t.Fatalf("busy message = %q", busy.Error())
	}
	// A sibling pass is a legitimate lone-pass retry target.
	if err := h.m.RetryPass(context.Background(), h.pid, layergen.PassDescribe); err != nil {
		t.Fatalf("sibling lone-pass retry: %v", err)
	}
	close(gate.gate)
	waitFor(t, 15*time.Second, "retry done event", func() bool {
		for _, ev := range h.events() {
			if ev == "retrydone" {
				return true
			}
		}
		return false
	})
	h.m.Wait(5 * time.Second)
}

// TestRetryRefusedWhileDraining pins the retry-side shutdown gate for both
// entry points.
func TestRetryRefusedWhileDraining(t *testing.T) {
	h := newHarness(t)
	if _, err := h.start(t, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "run to finish", func() bool {
		return h.latestRun(t).State == store.RunSuccessful
	})
	h.m.CancelAll()
	if err := h.m.RetryFrom(context.Background(), h.pid); !errors.Is(err, ErrDraining) {
		t.Fatalf("RetryFrom err = %v, want ErrDraining", err)
	}
	if err := h.m.RetryPass(context.Background(), h.pid, layergen.PassLayers); !errors.Is(err, ErrDraining) {
		t.Fatalf("RetryPass err = %v, want ErrDraining", err)
	}
}

// TestTerminalWriteIsIdempotent pins the row state machine tolerance: a
// retried completion on an already-terminal row is ignored, and the prune
// still fires (the retention application is idempotent by construction).
func TestTerminalWriteIsIdempotent(t *testing.T) {
	h := newHarness(t)
	branch, err := h.db.UpsertBranch(h.pid, "main")
	if err != nil {
		t.Fatal(err)
	}
	rowID, err := h.db.CreatePipelineRun(store.PipelineRun{
		RunID: "twice", ProjectID: h.pid, BranchID: branch.ID,
		State: store.RunRunning, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.m.FinishPipelineRun(h.pid, rowID, errors.New("harness exploded"))
	if run := h.latestRun(t); run.State != store.RunErrored || run.ErrorMessage != "harness exploded" {
		t.Fatalf("run = %s/%q, want errored with message", run.State, run.ErrorMessage)
	}
	// A late sibling completion must not overwrite the recorded outcome.
	h.m.FinishPipelineRun(h.pid, rowID, nil)
	if run := h.latestRun(t); run.State != store.RunErrored {
		t.Fatalf("run = %s, want the first outcome (errored)", run.State)
	}
	waitFor(t, time.Second, "prune fired twice", func() bool {
		return strings.Count(strings.Join(h.events(), ","), "prune:") == 2
	})
}

// TestPruneRunsOnTerminalAndSkipWrites pins retention injection: the
// manager applies the host's policy on a run's terminal write and on the
// empty-diff skip write, and the skip records a ready row plus the skipped
// event.
func TestPruneRunsOnTerminalAndSkipWrites(t *testing.T) {
	h := newHarness(t)
	res, err := h.start(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "run to finish", func() bool {
		return h.latestRun(t).State == store.RunSuccessful
	})
	if got := h.latestRun(t); got.RunID == "" || res.Pipe == nil {
		t.Fatal("run row missing run id")
	}
	if !h.pruneFiredFor(h.pid) {
		t.Fatal("terminal write did not trigger the injected prune")
	}

	// Empty-diff skip: committing the working change leaves a clean tree,
	// so the scope check finds nothing to review.
	runGit(t, h.repo, "add", "main.go")
	runGit(t, h.repo, "commit", "-m", "changes")
	res, err = h.start(t, nil)
	if !errors.Is(err, layergen.ErrEmptyDiff) {
		t.Fatalf("err = %v, want ErrEmptyDiff", err)
	}
	if !res.Skipped {
		t.Fatal("skip result not reported")
	}
	if run := h.latestRun(t); run.State != store.RunReady {
		t.Fatalf("skip row state = %s, want ready", run.State)
	}
	if !containsEvent(h.events(), "skipped") {
		t.Fatal("skip did not fire the OnSkipped callback")
	}
	if !h.pruneFiredFor(h.pid) {
		t.Fatal("skip write did not trigger the injected prune")
	}
}

func containsEvent(evs []string, want string) bool {
	for _, ev := range evs {
		if ev == want {
			return true
		}
	}
	return false
}

func (h *harness) pruneFiredFor(projectID string) bool {
	h.evMu.Lock()
	defer h.evMu.Unlock()
	for _, ev := range h.ev {
		if ev == "prune:"+projectID {
			return true
		}
	}
	return false
}

// TestCallbackOrderDuringRun pins the fan-out order: every pass transition
// of the current pipe evicts the host cache BEFORE the pass event fans
// out, and the run-done event lands after every pass event.
func TestCallbackOrderDuringRun(t *testing.T) {
	h := newHarness(t)
	if _, err := h.start(t, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "run done event", func() bool {
		return containsEvent(h.events(), "rundone")
	})
	evs := h.events()
	passDone := 0
	lastPassIdx := -1
	for i, ev := range evs {
		switch {
		case strings.HasPrefix(ev, "pass:"):
			passDone++
			lastPassIdx = i
			// The eviction for this transition must already have fired.
			found := false
			for j := 0; j < i; j++ {
				if evs[j] == "evict:"+h.pid {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("pass event %q at %d without a prior cache eviction", ev, i)
			}
		}
	}
	if passDone < 5 {
		t.Fatalf("pass events = %d, want all five passes", passDone)
	}
	if lastPassIdx > len(evs)-1 || evs[len(evs)-1] != "rundone" {
		t.Fatalf("last event = %q, want rundone after all pass events", evs[len(evs)-1])
	}
	if containsEvent(evs, "skipped") {
		t.Fatal("a non-empty run must not fire OnSkipped")
	}
	if !containsEvent(evs, "log:layers") {
		t.Fatal("pass log callback never fired")
	}
}

// TestStoreTouchesAfterCloseLogNotPanic pins the closed-database
// guarantee: pass goroutines can outlive the host, so late store touches
// are logged, never panicked.
func TestStoreTouchesAfterCloseLogNotPanic(t *testing.T) {
	h := newHarness(t)
	if _, err := h.start(t, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "run to finish", func() bool {
		return h.latestRun(t).State == store.RunSuccessful
	})
	run := h.latestRun(t)
	if err := h.db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	// Mirrors of a late pass completion, a failure output append, a
	// terminal write and an artifact persist against the closed DB.
	pipe := layergen.NewPipeline(layergen.Options{OutDir: t.TempDir()})
	h.m.RecordPasses(run.ID, pipe)
	h.m.HandlePass(h.pid, run.ID, pipe, t.TempDir(), layergen.PassState{Name: layergen.PassLayers, Error: "late failure"}, nil)
	h.m.finishPipelineRun(h.pid, run.ID, errors.New("late finish"))
	h.m.persistRunArtifact(run.ID, t.TempDir(), "some-run", store.ArtifactLayers)
}

// TestCancelProjectStopsLiveRun pins the graceful-stop path: the project's
// live contexts cancel, the pass fails with the cancellation reason, the
// row lands errored, and a second cancel reports zero.
func TestCancelProjectStopsLiveRun(t *testing.T) {
	h := newHarness(t)
	gate := newGated(layersBody)
	exec := instantExec()
	exec[layergen.PassLayers] = gate

	res, err := h.start(t, exec)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "layers pass running", func() bool {
		return res.Pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	if n := h.m.CancelProject(h.pid); n != 1 {
		t.Fatalf("cancelled %d contexts, want 1", n)
	}
	waitFor(t, 15*time.Second, "run row errored", func() bool {
		return h.latestRun(t).State == store.RunErrored
	})
	if msg := h.latestRun(t).ErrorMessage; msg == "" {
		t.Fatal("expected the cancellation reason in the run row")
	}
	h.m.Wait(5 * time.Second)
	// Entries remove themselves as their goroutines finish; once drained
	// nothing is live and a further cancel reports zero.
	if n := h.m.CancelProject(h.pid); n != 0 {
		t.Fatalf("cancel after drain hit %d contexts, want 0", n)
	}
	if got := h.m.CancelProjects(); got != 0 {
		t.Fatalf("cancel entries leaked after drain: %d", got)
	}
	if h.m.Running(h.pid) {
		t.Fatal("pipeline still running after stop")
	}
}
