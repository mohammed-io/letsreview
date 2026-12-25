package server

// Lifecycle acceptance tests: HTTP hardening (explicit timeouts, panic
// recovery), orphan-run recovery on boot, and graceful shutdown (pipeline
// cancellation kills the harness process group, the run row lands errored,
// and a restarted server shows it).

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// TestHTTPServerTimeoutsConfigured asserts the four explicit timeouts on
// the server the Serve paths build. Configured-value assertion is the
// chosen check (documented per the milestone): a slowloris simulation
// would only re-test net/http's own ReadHeaderTimeout implementation,
// which is exactly the code path these fields drive.
func TestHTTPServerTimeoutsConfigured(t *testing.T) {
	srv := newHTTPServer(http.NewServeMux())
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 5s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 30*time.Second {
		t.Fatalf("ReadTimeout = %v, want 30s", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 60*time.Second {
		t.Fatalf("WriteTimeout = %v, want 60s", srv.WriteTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Fatalf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
}

// TestRecoverMiddlewareReturnsJSON500ForAPI turns a panicking API handler
// into a JSON 500 the polling UI can render.
func TestRecoverMiddlewareReturnsJSON500ForAPI(t *testing.T) {
	boom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("exploding handler")
	})
	handler := withRecover(boom)

	req := httptest.NewRequest(http.MethodGet, "/api/projects/x/change-stack/overview", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 from panicking API handler, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("expected JSON content type, got %q", ct)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v (%s)", err, rec.Body.String())
	}
	if body["error"] == "" {
		t.Fatalf("expected an error message, got %s", rec.Body.String())
	}
}

// TestRecoverMiddlewareKeepsNetHTTPDefaultForNonAPI re-panics outside
// /api/* so net/http's default handling (log + drop the connection)
// applies unchanged.
func TestRecoverMiddlewareKeepsNetHTTPDefaultForNonAPI(t *testing.T) {
	boom := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("exploding static handler")
	})
	handler := withRecover(boom)

	req := httptest.NewRequest(http.MethodGet, "/assets/app.js", nil)
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("expected the panic to propagate on non-API paths (net/http default)")
			}
		}()
		handler.ServeHTTP(httptest.NewRecorder(), req)
	}()
}

// TestRecoverMiddlewareLetsHandlersWrite applies to healthy handlers too:
// a normal response passes through untouched.
func TestRecoverMiddlewareLetsHandlersWrite(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	rec := httptest.NewRecorder()
	withRecover(ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != `{"status":"ok"}` {
		t.Fatalf("healthy handler changed: %d %s", rec.Code, rec.Body.String())
	}
}

// TestOrphanRunsErroredOnBoot plants a 'running' run row the way a killed
// process leaves one, reopens the database through a new server, and
// expects the row errored with the restart message — plus terminal rows
// untouched and the restarted server reporting the failure instead of a
// forever spinner.
func TestOrphanRunsErroredOnBoot(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	// First process: record two finished runs and one running run (the
	// future orphan, newest like a run killed mid-flight), then "die".
	app := newTestServer(t, repo, WithDBPath(dbPath))
	projectID := onlyProjectID(t, app)
	branch, err := app.store.db.UpsertBranch(projectID, "main")
	if err != nil {
		t.Fatalf("upsert branch: %v", err)
	}
	now := time.Now().UTC()
	doneRow, err := app.store.db.CreatePipelineRun(store.PipelineRun{
		RunID: "done-run", ProjectID: projectID, BranchID: branch.ID,
		State: store.RunRunning, DiffHash: "hash-done", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("create done run: %v", err)
	}
	if err := app.store.db.UpdatePipelineRunState(doneRow, store.RunSuccessful); err != nil {
		t.Fatalf("finish done run: %v", err)
	}
	if _, err := app.store.db.CreatePipelineRun(store.PipelineRun{
		RunID: "orphan-run", ProjectID: projectID, BranchID: branch.ID,
		State: store.RunRunning, PID: os.Getpid(), DiffHash: "hash-orphan",
		CreatedAt: now, StartedAt: &now,
	}); err != nil {
		t.Fatalf("create running run: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	// Second process: boot recovery must repair the orphan before serving.
	reopened := newTestServer(t, repo, WithDBPath(dbPath))
	orphan, err := reopened.store.db.GetRunByRunID("orphan-run")
	if err != nil {
		t.Fatalf("read orphan run: %v", err)
	}
	if orphan.State != store.RunErrored {
		t.Fatalf("expected orphan run errored, got %q", orphan.State)
	}
	if orphan.ErrorMessage != "interrupted by server restart" {
		t.Fatalf("expected restart message, got %q", orphan.ErrorMessage)
	}
	if orphan.ErroredAt == nil {
		t.Fatal("expected errored_at set on the recovered run")
	}
	if orphan.PID != 0 {
		t.Fatalf("expected pid cleared on the recovered run, got %d", orphan.PID)
	}
	done, err := reopened.store.db.GetRunByRunID("done-run")
	if err != nil {
		t.Fatalf("read done run: %v", err)
	}
	if done.State != store.RunSuccessful {
		t.Fatalf("terminal run must be untouched, got %q", done.State)
	}

	// The UI polls the pipeline endpoint: an honest failure, not a spinner.
	status := pipelineStatus(t, reopened.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
	if status["overall"] != "failed" {
		t.Fatalf("expected overall failed after restart, got %v", status["overall"])
	}
}

// TestPipelineCallbacksSurviveClose drives the exact hooks the OnPass
// wrapper and the run goroutine call — after Close. A pass goroutine can
// outlive its server (Close does not wait for passes), and its store
// writes must log against the closed database instead of panicking on the
// nil handle the old Close left behind (regression: SetPipelinePasses on
// a nil receiver crashed the whole process after shutdown).
func TestPipelineCallbacksSurviveClose(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")
	app := newTestServer(t, repo, WithDBPath(dbPath))
	projectID := onlyProjectID(t, app)
	branch, err := app.store.db.UpsertBranch(projectID, "main")
	if err != nil {
		t.Fatalf("upsert branch: %v", err)
	}
	now := time.Now().UTC()
	rowID, err := app.store.db.CreatePipelineRun(store.PipelineRun{
		RunID: "late-callback", ProjectID: projectID, BranchID: branch.ID,
		State: store.RunRunning, PID: os.Getpid(), CreatedAt: now, StartedAt: &now,
	})
	if err != nil {
		t.Fatalf("create running run: %v", err)
	}
	pipe := layergen.NewPipeline(layergen.Options{}) // idle state machine, no processes

	if err := app.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("second Close must stay idempotent: %v", err)
	}

	// A late pass completion — with a pass error, so the AppendPipelineOutput
	// path runs too — plus the direct record and terminal writes: each must
	// tolerate the closed store.
	app.Runner.HandlePass(projectID, rowID, pipe, "", layergen.PassState{
		Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassFailed, Error: "harness died late",
	}, nil)
	app.Runner.RecordPasses(rowID, pipe)
	app.Runner.FinishPipelineRun(projectID, rowID, errors.New("late failure"))

	// The late writes were rejected by the closed database, not half-applied:
	// the row stays 'running' until the next boot repairs it as an orphan.
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer db.Close()
	run, err := db.GetRunByRunID("late-callback")
	if err != nil {
		t.Fatalf("read run after close: %v", err)
	}
	if run.State != store.RunRunning {
		t.Fatalf("expected the post-close row untouched as running, got %q", run.State)
	}
}

// hangAgent writes a fake harness binary that never finishes: the pass
// runs until the server cancels its context. The name carries "agy" so the
// capability gate accepts it, and the temp path doubles as a unique
// process-list marker.
func hangAgent(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agent script is unix-only")
	}
	path := filepath.Join(t.TempDir(), "hang-agy.sh")
	script := "#!/bin/sh\nsleep 30\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// flipFlopLayersAgent returns a fake layers harness that succeeds instantly
// until the sentinel file (second return value) appears, then hangs like
// hangAgent. Same script path (same ps marker) for both invocations: the
// main run's layers pass completes, the retried layers pass hangs once the
// test creates the sentinel.
func flipFlopLayersAgent(t *testing.T) (string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agent script is unix-only")
	}
	sentinel := filepath.Join(t.TempDir(), "go-hang")
	path := filepath.Join(t.TempDir(), "flip-agy.sh")
	script := "#!/bin/sh\n" +
		"if [ -f " + sentinel + " ]; then\n  sleep 30\nfi\n" +
		"printf '%s\\n' '{\"__op\":\"add\",\"id\":\"file-1\",\"row\":\"grouping\",\"fileId\":\"file-1\",\"layerTitle\":\"Pipe layer\",\"layerDescription\":\"d\",\"summary\":\"s\"}' >> \"$PWD/output/result.jsonl\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(sentinel) })
	return path, sentinel
}

// processesMatching counts live processes whose command line contains the
// marker (the fake harness's script path is unique per test).
func processesMatching(t *testing.T, marker string) int {
	t.Helper()
	out, err := exec.Command("ps", "-Ao", "args=").CombinedOutput()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, marker) {
			n++
		}
	}
	return n
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestShutdownCancelsPipelineKillsHarnessAndErrorsRun is the graceful
// shutdown acceptance: with a live pipeline running a real (fake,
// long-sleeping) harness child, shutting the server down kills the harness
// process group, records the run row as errored, and a server restarted on
// the same database shows the failure.
func TestShutdownCancelsPipelineKillsHarnessAndErrorsRun(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")
	agent := hangAgent(t)

	app := newTestServer(t, repo, WithDBPath(dbPath))
	projectID := onlyProjectID(t, app)

	pipe, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Bin:     agent,
		Timeout: time.Minute,
	})
	if err != nil {
		t.Fatalf("start pipeline: %v", err)
	}
	// The pass is running and the harness child is actually alive.
	waitFor(t, 15*time.Second, "layers pass running", func() bool {
		return pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	waitFor(t, 15*time.Second, "harness process alive", func() bool {
		return processesMatching(t, agent) > 0
	})

	// Serve, then shut down the way SIGTERM does: context canceled.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer listener.Close()
	serveCtx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- app.ServeWithShutdown(serveCtx, listener) }()
	cancel()
	select {
	case err := <-serveErr:
		if err != nil {
			t.Fatalf("serve returned error: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("ServeWithShutdown did not return after cancellation")
	}

	// The harness process group is gone: no descendant survived shutdown.
	if n := processesMatching(t, agent); n != 0 {
		t.Fatalf("expected harness process group gone after shutdown, %d process(es) still match", n)
	}

	// The run row landed terminal: errored, with the harness cancel reason.
	var run store.PipelineRun
	waitFor(t, 10*time.Second, "run row errored", func() bool {
		runs, err := app.store.db.ListRuns(projectID, 1)
		if err != nil || len(runs) == 0 {
			return false
		}
		run = runs[0]
		return run.State == store.RunErrored
	})
	if run.ErrorMessage == "" {
		t.Fatal("expected the run row to carry the cancel reason")
	}
	if run.ErroredAt == nil || run.PID != 0 {
		t.Fatalf("expected errored_at set and pid cleared, got %+v", run)
	}

	// Second start on the same database shows the interrupted run. The
	// review database is single-owner: the first server must release the
	// store lock before the restart reopens the file.
	app.Close()
	reopened := newTestServer(t, repo, WithDBPath(dbPath))
	status := pipelineStatus(t, reopened.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
	if status["overall"] != "failed" {
		t.Fatalf("expected restarted server to report failed, got %v", status["overall"])
	}
	layers := passByName(status, "layers")
	if layers == nil || layers["status"] != "failed" || layers["error"] == "" {
		t.Fatalf("expected layers pass failed with error, got %v", layers)
	}
}

// TestShutdownCancelsLonePassRetryAndItsRun pins the cancel-slot
// regression: a lone-pass retry admitted next to the run's still-running
// pass must not overwrite the run's cancel entry. On SIGTERM BOTH harness
// process groups die and the run row lands terminal — the old one-slot
// registry left the original pass's context unreachable, its harness
// alive past shutdown, and its goroutine outliving the wait.
func TestShutdownCancelsLonePassRetryAndItsRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake agent scripts are unix-only")
	}
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	projectID := onlyProjectID(t, app)

	// Distinct harness scripts with distinct ps markers. The main run's
	// layers pass completes instantly, then describe, security and review
	// hang as the run's three live passes (layergen runs them
	// concurrently, so every non-layers pass is busy and layers is the
	// only idle retry target). The layers script flips on a sentinel: the
	// main invocation succeeds, the retried invocation hangs — same bin,
	// so the retried layers holds a live process next to the run's.
	layersAgent, hangSentinel := flipFlopLayersAgent(t)
	otherAgent := hangAgent(t)

	pipe, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:      filepath.Join(t.TempDir(), "pipe"),
		Bin:         layersAgent,
		LayersBin:   layersAgent,
		DescribeBin: otherAgent,
		SecurityBin: otherAgent,
		ReviewBin:   otherAgent,
		Timeout:     time.Minute,
	})
	if err != nil {
		t.Fatalf("start pipeline: %v", err)
	}
	waitFor(t, 15*time.Second, "run passes running", func() bool {
		passes := pipe.Snapshot().Passes
		return passes[1].Status == layergen.PassRunning &&
			passes[2].Status == layergen.PassRunning &&
			passes[3].Status == layergen.PassRunning
	})
	waitFor(t, 15*time.Second, "run harnesses alive", func() bool {
		return processesMatching(t, otherAgent) > 0
	})

	// Lone-pass retry while the run's describe, security and review passes
	// are still running: admitted by design — only the target pass itself
	// must be idle. Flip the layers script first, so the retried pass
	// hangs and holds a live harness process of its own.
	if err := os.WriteFile(hangSentinel, []byte("hang"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{"pass":"layers"}`))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 lone layers retry, got %d: %s", rec.Code, rec.Body.String())
	}
	waitFor(t, 15*time.Second, "layers retry pass running", func() bool {
		return pipe.Snapshot().Passes[0].Status == layergen.PassRunning
	})
	waitFor(t, 15*time.Second, "retry harness alive", func() bool {
		return processesMatching(t, layersAgent) > 0
	})

	// SIGTERM-equivalent: cancel every live pipeline context.
	app.Runner.CancelAll()

	// ALL harness process groups die — the original run's describe,
	// security and review passes AND the retried layers. The old one-slot
	// cancel registry let the retry overwrite the run's entry, leaving the
	// run's own passes uncancellable and alive past shutdown.
	waitFor(t, 15*time.Second, "original run harnesses gone", func() bool {
		return processesMatching(t, otherAgent) == 0
	})
	waitFor(t, 15*time.Second, "retry layers harness gone", func() bool {
		return processesMatching(t, layersAgent) == 0
	})

	// The run row lands terminal with the cancel reason...
	var run store.PipelineRun
	waitFor(t, 10*time.Second, "run row errored", func() bool {
		runs, err := app.store.db.ListRuns(projectID, 1)
		if err != nil || len(runs) == 0 {
			return false
		}
		run = runs[0]
		return run.State == store.RunErrored
	})
	if run.ErrorMessage == "" {
		t.Fatal("expected the run row to carry the cancel reason")
	}

	// ...and both goroutines drained: shutdown could wait for them, and
	// each removed exactly its own cancel entry.
	app.Runner.Wait(5 * time.Second)
	remaining := app.Runner.CancelProjects()
	if remaining != 0 {
		t.Fatalf("expected no live cancel entries after drain, got %d", remaining)
	}
}

// TestSessionEventsEndpoint serves the session's review events after a
// sequence cursor: the MCP long-poll replay source, 404 off-project, and
// an empty list (not an error) when nothing new.
func TestSessionEventsEndpoint(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	scope := scope(t, app)

	session := postJSON[Session](t, app.Handler(), scope+"/sessions", map[string]string{"mode": "working"})

	// No events yet: 200 with [].
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, scope+"/sessions/"+session.ID+"/events", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected empty event list, got %d: %s", rec.Code, rec.Body.String())
	}

	// An explanation publishes its event.
	postJSON[Explanation](t, app.Handler(), scope+"/sessions/"+session.ID+"/explanations", map[string]any{
		"filePath": "main.go", "startLine": 1, "endLine": 2, "body": "because",
	})

	var events []ReviewEvent
	getJSONInto(t, app.Handler(), scope+"/sessions/"+session.ID+"/events?after=0", &events)
	if len(events) != 1 || events[0].Type != "explanation_submitted" || events[0].Explanation == nil {
		t.Fatalf("expected the explanation_submitted event, got %#v", events)
	}
	if events[0].Seq == 0 {
		t.Fatal("expected a persisted sequence number")
	}

	// The cursor filters: nothing new after that seq.
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, scope+"/sessions/"+session.ID+"/events?after="+strconv.FormatInt(events[0].Seq, 10), nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected empty list after cursor, got %d: %s", rec.Code, rec.Body.String())
	}

	// Off-project session ids are 404, not leaked.
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, scope+"/sessions/nope/events", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown session, got %d", rec.Code)
	}
}

// getJSONInto decodes a GET JSON response into out (helper for the
// events endpoint, whose payload type has no generic wrapper yet).
func getJSONInto(t *testing.T, handler http.Handler, path string, out any) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("GET %s: decode: %v (%s)", path, err, rec.Body.String())
	}
}

// TestExplanationPublishesEvent pins the addExplanationFor side effect the
// event log depends on, at the store boundary.
func TestExplanationPublishesEvent(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	scope := scope(t, app)
	session := postJSON[Session](t, app.Handler(), scope+"/sessions", map[string]string{"mode": "working"})

	postJSON[Explanation](t, app.Handler(), scope+"/sessions/"+session.ID+"/explanations", map[string]any{
		"filePath": "main.go", "startLine": 3, "endLine": 3, "body": "guard is intentional",
	})

	events := app.Store().GetEventsAfter(session.ID, 0)
	if len(events) != 1 {
		t.Fatalf("expected exactly the explanation event, got %#v", events)
	}
	if events[0].Type != "explanation_submitted" {
		t.Fatalf("expected explanation_submitted, got %q", events[0].Type)
	}
	if events[0].Explanation == nil || events[0].Explanation.Body != "guard is intentional" {
		t.Fatalf("expected the explanation payload, got %#v", events[0].Explanation)
	}
	if events[0].SessionID != session.ID {
		t.Fatalf("expected session anchoring, got %#v", events[0])
	}
}
