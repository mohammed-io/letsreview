package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

func pipelineStatus(t *testing.T, handler http.Handler, path string) map[string]any {
	t.Helper()
	return getJSON[map[string]any](t, handler, path)
}

func waitForOverall(t *testing.T, handler http.Handler, path, want string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		status := pipelineStatus(t, handler, path)
		if overall, _ := status["overall"].(string); overall == want {
			return status
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pipeline overall %q, last: %v", want, status["overall"])
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func passByName(status map[string]any, name string) map[string]any {
	passes, _ := status["passes"].([]any)
	for _, p := range passes {
		m, _ := p.(map[string]any)
		if m["name"] == name {
			return m
		}
	}
	return nil
}

func TestPipelineStatusIdleWhenNeverRun(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	status := pipelineStatus(t, app.Handler(), scopedPath(onlyProjectID(t, app), "/change-stack/pipeline"))
	if status["overall"] != "idle" {
		t.Fatalf("expected idle overall, got %v", status)
	}
	passes, _ := status["passes"].([]any)
	if len(passes) != 5 {
		t.Fatalf("expected 5 pending passes, got %v", status)
	}
	layers := passByName(status, "layers")
	if layers["status"] != "pending" {
		t.Fatalf("expected layers pending, got %v", layers)
	}
	if layers["harness"] != "agy" {
		t.Fatalf("expected agy default for layers, got %v", layers)
	}
	security := passByName(status, "security")
	if security["harness"] != "agy" {
		t.Fatalf("expected agy default for security, got %v", security)
	}
}

func TestPipelineRetryRejectsUnknownPass(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	req := httptest.NewRequest(http.MethodPost, scopedPath(onlyProjectID(t, app), "/change-stack/pipeline/retry"), strings.NewReader(`{"pass":"nope"}`))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown pass, got %d: %s", rec.Code, rec.Body.String())
	}
}

// cannedAgent writes a script emitting canned pass JSON by prompt marker.
// The name carries "agy" so the capability gate accepts it; the OS sandbox
// wrapper is disabled because these tests exercise server plumbing, not
// isolation (the boundary tests exercise isolation).
func cannedAgent(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agent script is unix-only")
	}
	path := filepath.Join(t.TempDir(), "canned-agy.sh")
	script := "#!/bin/sh\n" +
		"if printf '%s' \"$*\" | grep -q 'coherent product capabilities'; then\n" +
		"  cat <<'LAYERS'\n```json\n" +
		`{"layers":[{"title":"Pipe layer","description":"d","files":[{"id":"file-1"}]}]}` +
		"\n```\nLAYERS\n" +
		"elif printf '%s' \"$*\" | grep -q 'writes prose only'; then\n" +
		"  cat <<'DESCRIBE'\n```json\n" +
		`{"files":[{"id":"file-1","summary":"s","summaries":[{"lines":[1,2],"severity":"low","text":"t"}]}],"summary":"Pipe changes. Nothing risky."}` +
		"\n```\nDESCRIBE\n" +
		"elif printf '%s' \"$*\" | grep -q 'attacker-controlled inputs'; then\n" +
		"  cat <<'SEC'\n```json\n" +
		`{"schemaVersion":2,"candidates":[],"empty":true}` +
		"\n```\nSEC\n" +
		"elif printf '%s' \"$*\" | grep -q 'Draw sequence diagrams'; then\n" +
		"  cat <<'DIAGRAMS'\n```json\n" +
		`{"diagrams":[{"layerId":1,"diagrams":[{"title":"Pipe flow","participants":["Client","Storage"],"messages":[{"from":0,"to":1,"label":"Write the file"}]}]}]}` +
		"\n```\nDIAGRAMS\n" +
		"else\n" +
		"  cat <<'REV'\n```json\n" +
		`{"schemaVersion":2,"candidates":[],"empty":true}` +
		"\n```\nREV\n" +
		"fi\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPipelineRunsToDoneAndFeedsStack(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	projectID := onlyProjectID(t, app)

	out := filepath.Join(t.TempDir(), "pipe")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     cannedAgent(t),
		Timeout: 30 * time.Second,
	})

	status := waitForOverall(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"), "done", 30*time.Second)
	for _, name := range []string{"layers", "describe", "security", "review"} {
		p := passByName(status, name)
		if p["status"] != "done" {
			t.Fatalf("expected %s done, got %v", name, p)
		}
	}

	// The adapter recorded the run: successful. Terminal rows zero the pid
	// (the schema keeps pid only for live runs).
	run := waitForRunState(t, app, store.RunSuccessful)
	if run.PID != 0 {
		t.Fatalf("expected pid 0 on the successful row, got %d", run.PID)
	}
	if run.DiffHash == "" {
		t.Fatal("expected the run row to record the diff hash")
	}
	var passes []store.PassState
	if err := json.Unmarshal(run.Passes, &passes); err != nil {
		t.Fatalf("decode run passes: %v", err)
	}
	if len(passes) != 5 {
		t.Fatalf("expected 4 recorded passes, got %d", len(passes))
	}
	for _, p := range passes {
		if p.Status != "done" {
			t.Fatalf("expected recorded pass %s done, got %q", p.Name, p.Status)
		}
	}

	// The generated layers artifact flows into the stack overview.
	overview := getStack[map[string]any](t, app.Handler(), scopedPath(projectID, "/change-stack/overview"))
	layers, _ := overview["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("expected 1 generated layer, got %d", len(layers))
	}
	layer, _ := layers[0].(map[string]any)
	if layer["title"] != "Pipe layer" {
		t.Fatalf("expected generated layer title, got %#v", layer["title"])
	}
}

func TestPipelineFailedSiblingKeepsSuccessfulOutputsAfterRestart(t *testing.T) {
	for _, failed := range []layergen.PassName{layergen.PassDescribe, layergen.PassSecurity, layergen.PassReview} {
		t.Run(string(failed), func(t *testing.T) {
			repo := makeRepo(t)
			dbPath := filepath.Join(t.TempDir(), "test.db")
			app, err := New(repo, WithDBPath(dbPath))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { app.Close() })
			pid := onlyProjectID(t, app)
			runners := map[layergen.PassName]layergen.AgentRunner{
				layergen.PassLayers:   fakeRunner{body: sseLayersBody},
				layergen.PassDescribe: fakeRunner{body: sseDescribeBody},
				layergen.PassSecurity: fakeRunner{body: sseEmptyPass},
				layergen.PassReview:   fakeRunner{body: `{"schemaVersion":2,"candidates":[{"kind":"correctness","severity":"major","confidence":"high","title":"Lost update","detail":"e.g. when the caller saves twice, the second update is lost.","primaryEvidence":"e-1","verification":"Save twice and read back."}]}`},
				layergen.PassDiagrams: fakeRunner{body: `{"diagrams":[{"layerId":1,"diagrams":[{"title":"Save flow","participants":["Client","Storage"],"messages":[{"from":0,"to":1,"label":"Save the update"}]}]}]}`},
			}
			runners[failed] = failRunner{err: errors.New("sibling failed")}
			out := filepath.Join(t.TempDir(), "pipe")
			if _, err := app.StartPipeline(context.Background(), pid, layergen.Options{OutDir: out, Exec: runners, SecondOpinion: layergen.SecondOpinionOff}); err != nil {
				t.Fatal(err)
			}
			waitForRunState(t, app, store.RunErrored)
			app.Close()
			if err := os.RemoveAll(out); err != nil {
				t.Fatal(err)
			}
			restarted, err := New(repo, WithDBPath(dbPath))
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			overview := getStack[map[string]any](t, restarted.Handler(), scopedPath(pid, "/change-stack/overview"))
			layers := overview["layers"].([]any)
			layer := layers[0].(map[string]any)
			if diagrams, _ := layer["diagrams"].([]any); len(diagrams) != 1 {
				t.Fatalf("successful diagrams lost after %s failure: %v", failed, layer["diagrams"])
			}
			if failed != layergen.PassReview {
				if findings, _ := overview["findings"].([]any); len(findings) != 1 {
					t.Fatalf("successful review lost after %s failure: %v", failed, overview["findings"])
				}
			}
		})
	}
}

// TestStackServesFromStoreAfterRunAndRestart pins the QALAMIO-54 serving
// contract: content persists with its run row, and a fresh server on the
// same DB serves layers + findings with the run's artifact files deleted
// from disk — the store, not the filesystem, is the source of truth.
func TestStackServesFromStoreAfterRunAndRestart(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "test.db")
	app, err := New(repo, WithDBPath(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	projectID := onlyProjectID(t, app)

	out := filepath.Join(t.TempDir(), "pipe")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     cannedAgent(t),
		Timeout: 30 * time.Second,
	})
	waitForOverall(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"), "done", 30*time.Second)

	// Content is in the store: both documents ride the run row.
	run := waitForRunState(t, app, store.RunSuccessful)
	if _, err := app.store.db.GetRunArtifact(run.ID, store.ArtifactLayers); err != nil {
		t.Fatalf("layers content missing from store after run: %v", err)
	}
	if _, err := app.store.db.GetRunArtifact(run.ID, store.ArtifactFindings); err != nil {
		t.Fatalf("findings content missing from store after run: %v", err)
	}
	app.Close()

	// The on-disk trace goes away entirely (per-run private dir deleted).
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}

	// A restarted server on the same DB serves the same content.
	restarted, err := New(repo, WithDBPath(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	overview := getStack[map[string]any](t, restarted.Handler(), scopedPath(projectID, "/change-stack/overview"))
	layers, _ := overview["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("expected the generated layer from the store, got %d layers", len(layers))
	}
	layer, _ := layers[0].(map[string]any)
	if layer["title"] != "Pipe layer" {
		t.Fatalf("expected generated layer title from store, got %#v", layer["title"])
	}
}

// TestCommitChangeMarksStaleWithoutDiffChange pins the QALAMIO-50 commit
// invalidation: amending HEAD (same tree, new sha) keeps the diff hash
// untouched but still marks the served pipeline stale — regenerate
// affordances must appear.
func TestCommitChangeMarksStaleWithoutDiffChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake harness and git amend semantics")
	}
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	projectID := onlyProjectID(t, app)

	out := filepath.Join(t.TempDir(), "pipe")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     cannedAgent(t),
		Timeout: 30 * time.Second,
	})
	waitForOverall(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"), "done", 30*time.Second)

	staleAt := func() bool {
		status := pipelineStatus(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
		stale, _ := status["stale"].(bool)
		return stale
	}
	if staleAt() {
		t.Fatal("expected fresh results after the run, got stale=true")
	}

	// Amend HEAD: new commit sha, identical tree — the working-tree diff
	// (and its hash) is unchanged; only the commit identity moved. The
	// committer date is pinned because git timestamps carry 1-second
	// resolution: amending within the same second reproduces the identical
	// sha and stale=false would be correct.
	amend := exec.Command("git", "commit", "--amend", "--no-edit", "-q")
	amend.Dir = repo
	amend.Env = append(os.Environ(),
		"GIT_AUTHOR_DATE=2026-01-01T00:00:01Z",
		"GIT_COMMITTER_DATE=2026-01-01T00:00:01Z",
	)
	if output, err := amend.CombinedOutput(); err != nil {
		t.Fatalf("git commit --amend: %v\n%s", err, output)
	}

	if !staleAt() {
		t.Fatal("expected stale=true after the amend")
	}
}

func TestPipelineFailureAndRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("relies on /bin/false")
	}
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	projectID := onlyProjectID(t, app)

	out := filepath.Join(t.TempDir(), "pipe")
	failingAgent := filepath.Join(t.TempDir(), "failing-agy.sh")
	if err := os.WriteFile(failingAgent, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pipe, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     failingAgent,
		Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("start pipeline: %v", err)
	}
	if pipe == nil {
		t.Fatal("expected pipeline to start")
	}
	status := waitForOverall(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"), "failed", 15*time.Second)
	layers := passByName(status, "layers")
	if layers["status"] != "failed" || layers["error"] == "" {
		t.Fatalf("expected failed layers with error, got %v", layers)
	}
	// The adapter recorded the failure: errored row with the harness's
	// (secret-redacted) stderr tail as the message and a captured output.
	run := waitForRunState(t, app, store.RunErrored)
	if run.ErrorMessage == "" {
		t.Fatal("expected the errored row to carry the failure message")
	}
	if run.PID != 0 {
		t.Fatalf("expected pid 0 on the errored row, got %d", run.PID)
	}
	if run.RawOutput == "" {
		t.Fatal("expected the errored row to capture the pass output")
	}

	// Retry while failed is accepted and re-attempts the pass. The retry runs
	// in the background, so wait for the second attempt to fail rather than
	// matching the stale first-attempt snapshot.
	req := httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{"pass":"layers"}`))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 retry, got %d: %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		status = pipelineStatus(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
		layers = passByName(status, "layers")
		if status["overall"] == "failed" && layers["attempt"] == float64(2) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for retried failure, last: %v", status)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// A named retry while a *different* pass runs is accepted and re-runs
	// only that pass: security sleeps, review returns immediately, so
	// retrying review must reach attempt 2 while security never restarts.
	hangSecurity := filepath.Join(t.TempDir(), "hang-security-agy.sh")
	hangScript := "#!/bin/sh\n" +
		"if printf '%s' \"$*\" | grep -q 'coherent product capabilities'; then\n" +
		"  cat <<'LAYERS'\n```json\n" +
		`{"layers":[{"title":"Pipe layer","description":"d","files":[{"id":"file-1"}]}]}` +
		"\n```\nLAYERS\n" +
		"elif printf '%s' \"$*\" | grep -q 'writes prose only'; then\n" +
		"  cat <<'DESCRIBE'\n```json\n" +
		`{"files":[{"id":"file-1","summary":"s","summaries":[{"lines":[1,2],"severity":"low","text":"t"}]}],"summary":"Pipe changes. Nothing risky."}` +
		"\n```\nDESCRIBE\n" +
		"elif printf '%s' \"$*\" | grep -q 'attacker-controlled inputs'; then\n" +
		"  sleep 12\n" +
		"else\n" +
		"  cat <<'REV'\n```json\n" +
		`{"schemaVersion":2,"candidates":[],"empty":true}` +
		"\n```\nREV\n" +
		"fi\n"
	if err := os.WriteFile(hangSecurity, []byte(hangScript), 0o755); err != nil {
		t.Fatal(err)
	}
	out3 := filepath.Join(t.TempDir(), "pipe3")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out3,
		Bin:     hangSecurity,
		Timeout: 60 * time.Second,
	})
	deadline = time.Now().Add(10 * time.Second)
	for {
		status = pipelineStatus(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
		sec := passByName(status, "security")
		rev := passByName(status, "review")
		if sec["status"] == "running" && rev["status"] == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for running security + done review, last: %v", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// While the run is live its row tracks this process; the pid zeroing
	// only happens on the terminal transition.
	if live := newestRun(t, app); live.State != store.RunRunning || live.PID != os.Getpid() {
		t.Fatalf("expected running row with pid %d, got state=%q pid=%d", os.Getpid(), live.State, live.PID)
	}
	req = httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{"pass":"review"}`))
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 lone review retry, got %d: %s", rec.Code, rec.Body.String())
	}
	deadline = time.Now().Add(15 * time.Second)
	for {
		status = pipelineStatus(t, app.Handler(), scopedPath(projectID, "/change-stack/pipeline"))
		sec := passByName(status, "security")
		rev := passByName(status, "review")
		if rev["attempt"] == float64(2) && rev["status"] == "done" {
			if sec["attempt"] != float64(1) || sec["status"] != "running" {
				t.Fatalf("security must stay on attempt 1 running, got %v", sec)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for lone review retry, last: %v", status)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// An empty (resume-tail) retry while anything runs is still rejected.
	req = httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{}`))
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for tail resume while running, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestStartPipelineSkipsEmptyScope verifies a clean working tree starts no
// pipeline at all: StartPipeline returns ErrEmptyDiff, registers nothing,
// and the retry endpoint reports empty instead of launching a run.
func TestStartPipelineSkipsEmptyScope(t *testing.T) {
	dir := t.TempDir()
	run(t, dir, "git", "init")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	run(t, dir, "git", "config", "user.name", "Test User")
	run(t, dir, "git", "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "add", "main.go")
	run(t, dir, "git", "commit", "-m", "initial")
	app := newTestServer(t, dir)

	projectID := onlyProjectID(t, app)

	pipe, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir: filepath.Join(t.TempDir(), "pipe"),
	})
	if !errors.Is(err, layergen.ErrEmptyDiff) {
		t.Fatalf("expected ErrEmptyDiff, got pipe=%v err=%v", pipe, err)
	}
	if pipe != nil {
		t.Fatal("expected no pipeline for an empty scope")
	}
	// The skip is recorded: a ready row (finished without an AI run) whose
	// pid is zero.
	run := newestRun(t, app)
	if run.State != store.RunReady {
		t.Fatalf("expected ready run row for empty diff, got %q", run.State)
	}
	if run.PID != 0 {
		t.Fatalf("expected pid 0 on the ready row, got %d", run.PID)
	}

	req := httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 empty, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"empty"`) {
		t.Fatalf("expected empty status, got %s", rec.Body.String())
	}
}

// TestConcurrentFirstRetryAdmitsOneRun pins admission atomicity: concurrent
// first-run retry requests (no pipeline registered yet) must yield exactly
// ONE admitted run. The old check-then-swap let every request pass the
// admission test before any of them registered, producing duplicate run
// rows and concurrent harness invocations for one project.
func TestConcurrentFirstRetryAdmitsOneRun(t *testing.T) {
	repo := makeRepo(t)
	// A gated layers pass holds the admitted run live for the whole burst,
	// so the invariant is exact: one running row, everything else either
	// rejected as already-starting (409) or deduped against the live pipe.
	gate := newGated(sseLayersBody)
	app := newTestServer(t, repo, WithPipelineOptions(layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(gate, nil, nil, nil),
	}))
	projectID := onlyProjectID(t, app)

	const n = 6
	codes := make(chan int, n)
	for range n {
		go func() {
			req := httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{}`))
			rec := httptest.NewRecorder()
			app.Handler().ServeHTTP(rec, req)
			codes <- rec.Code
		}()
	}
	received := 0
	for i := range n {
		received = i + 1
		select {
		case code := <-codes:
			if code >= http.StatusInternalServerError {
				t.Fatalf("expected no server errors from the burst, got %d", code)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("timed out collecting retry responses (%d/%d)", received, n)
		}
	}

	// Exactly one run was admitted — one live row, and no retired sibling
	// rows from racing setups.
	runs, err := app.store.db.ListRuns(projectID, 10)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	states := []string{}
	live := 0
	for _, r := range runs {
		states = append(states, r.State)
		if r.State == store.RunRunning {
			live++
		}
	}
	if live != 1 {
		t.Fatalf("expected exactly 1 admitted run, got %d (row states %v)", live, states)
	}

	// Drain the admitted run to a clean terminal row.
	close(gate.gate)
	waitForRunState(t, app, store.RunSuccessful)
}

// newestRun returns the project's newest pipeline_runs row.
func newestRun(t *testing.T, app *Server) store.PipelineRun {
	t.Helper()
	runs, err := app.store.db.ListRuns(onlyProjectID(t, app), 1)
	if err != nil || len(runs) == 0 {
		t.Fatalf("expected 1 run row, got %d (err=%v)", len(runs), err)
	}
	return runs[0]
}

// waitForRunState polls until the newest run row reaches want (the row
// transition happens after the live pipeline already reports its final
// state).
func waitForRunState(t *testing.T, app *Server, want string) store.PipelineRun {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run := newestRun(t, app)
		if run.State == want {
			return run
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for run state %q, got %q (err=%q)", want, run.State, run.ErrorMessage)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestPipelineSnapshotFromPersistedState verifies a server restart serves the
// state machine persisted in <repo>/.git/letsreview/state.json, and flags it
// stale when the live diff no longer matches the recorded diff hash.
func TestPipelineSnapshotFromPersistedState(t *testing.T) {
	repo := makeRepo(t)
	stateDir := filepath.Join(repo, ".git", "letsreview")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := layergen.PersistedState{
		Overall:  layergen.PassDone,
		DiffHash: "deadbeefdeadbeef",
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassDone, DurationMs: 900},
			{Name: layergen.PassSecurity, Title: "Security analysis", Status: layergen.PassDone, DurationMs: 800},
			{Name: layergen.PassReview, Title: "Code review", Status: layergen.PassDone, DurationMs: 700},
		},
		Artifacts: map[string]layergen.ArtifactInfo{},
	}
	if err := layergen.SavePersistedState(filepath.Join(stateDir, "state.json"), state); err != nil {
		t.Fatal(err)
	}

	app := newTestServer(t, repo)

	status := pipelineStatus(t, app.Handler(), scopedPath(onlyProjectID(t, app), "/change-stack/pipeline"))
	if status["overall"] != "done" {
		t.Fatalf("expected persisted overall done, got %v", status["overall"])
	}
	if status["diffHash"] != "deadbeefdeadbeef" {
		t.Fatalf("expected persisted diffHash, got %v", status["diffHash"])
	}
	// The live working tree differs from the recorded hash → stale.
	if stale, _ := status["stale"].(bool); !stale {
		t.Fatalf("expected stale=true against a changed diff, got %v", status["stale"])
	}
}

// TestPipelineSnapshotLegacyStateHasNoStale keeps the wire contract for
// states recorded before provenance existed: no diffHash, no stale key.
func TestPipelineSnapshotLegacyStateHasNoStale(t *testing.T) {
	repo := makeRepo(t)
	stateDir := filepath.Join(repo, ".git", "letsreview")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := layergen.PersistedState{
		Overall: layergen.PassDone,
		Passes: []layergen.PassState{
			{Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassDone},
			{Name: layergen.PassSecurity, Title: "Security analysis", Status: layergen.PassDone},
			{Name: layergen.PassReview, Title: "Code review", Status: layergen.PassDone},
		},
		Artifacts: map[string]layergen.ArtifactInfo{},
	}
	if err := layergen.SavePersistedState(filepath.Join(stateDir, "state.json"), state); err != nil {
		t.Fatal(err)
	}

	app := newTestServer(t, repo)

	status := pipelineStatus(t, app.Handler(), scopedPath(onlyProjectID(t, app), "/change-stack/pipeline"))
	if status["overall"] != "done" {
		t.Fatalf("expected persisted overall done, got %v", status["overall"])
	}
	if _, present := status["stale"]; present {
		t.Fatalf("legacy state must not carry a stale key, got %v", status["stale"])
	}
}

// onlyProjectID returns the single project a fresh New(repo) server holds.
func onlyProjectID(t *testing.T, app *Server) string {
	t.Helper()
	projects := app.Store().ListProjects()
	if len(projects) != 1 {
		t.Fatalf("expected exactly 1 project, got %d", len(projects))
	}
	return projects[0].ID
}

// onlyProjectIDForRepo returns the registered project backing repoPath.
func onlyProjectIDForRepo(t *testing.T, app *Server, repoPath string) string {
	t.Helper()
	for _, p := range app.Store().ListProjects() {
		if p.RepoPath == repoPath {
			return p.ID
		}
	}
	t.Fatalf("no project registered for %s", repoPath)
	return ""
}

// scopedPath builds a project-scoped API path for tests.
func scopedPath(projectID, suffix string) string {
	return "/api/projects/" + projectID + suffix
}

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

// The pass-log endpoint serves the captured agent stdout of the newest
// run: 404 before any run exists, 400 for an unknown pass, and the stored
// log once one was captured (QALAMIO-52).
func TestPipelineLogEndpoint(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	pid := onlyProjectID(t, app)

	get := func(query string) (*httptest.ResponseRecorder, string) {
		req := httptest.NewRequest(http.MethodGet, scopedPath(pid, "/change-stack/pipeline/log"+query), nil)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		return rec, rec.Body.String()
	}

	if rec, _ := get("?pass=layers"); rec.Code != http.StatusNotFound {
		t.Fatalf("log with no run = %d, want 404", rec.Code)
	}
	if rec, body := get("?pass=nope"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown pass = %d, want 400 (%s)", rec.Code, body)
	}

	branch, err := app.store.db.UpsertBranch(pid, "main")
	if err != nil {
		t.Fatalf("seed branch: %v", err)
	}
	rowID, err := app.store.db.CreatePipelineRun(store.PipelineRun{
		RunID: "logrun1", ProjectID: pid, BranchID: branch.ID, State: store.RunRunning,
	})
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}
	if err := app.store.db.AppendPassLog(rowID, "layers", "[fake runner]\nraw model output\n"); err != nil {
		t.Fatalf("append log: %v", err)
	}

	rec, body := get("?pass=layers")
	if rec.Code != http.StatusOK {
		t.Fatalf("log after capture = %d, want 200 (%s)", rec.Code, body)
	}
	if !strings.Contains(body, "raw model output") || !strings.Contains(body, `"pass":"layers"`) {
		t.Fatalf("log payload missing fields, got %s", body)
	}
}

// TestPipelineStopCancelsLiveRun drives POST .../pipeline/stop against a
// gated run: the tracked context cancels, the blocked pass fails with the
// cancellation reason, and the run row lands errored. An idle project
// answers 409.
func TestPipelineStopCancelsLiveRun(t *testing.T) {
	repo := makeRepo(t)
	gate := newGated(sseLayersBody)
	app := newTestServer(t, repo, WithPipelineOptions(layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(gate, nil, nil, nil),
	}))
	projectID := onlyProjectID(t, app)

	// Nothing in flight: conflict.
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/stop"), nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("idle stop: expected 409, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Start a run and let it block on the gated layers pass.
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/retry"), strings.NewReader(`{}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("start: expected 202, got %d (%s)", rec.Code, rec.Body.String())
	}
	waitForRunState(t, app, store.RunRunning)

	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, scopedPath(projectID, "/change-stack/pipeline/stop"), nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("stop: expected 202, got %d (%s)", rec.Code, rec.Body.String())
	}
	run := waitForRunState(t, app, store.RunErrored)
	if !strings.Contains(strings.ToLower(run.ErrorMessage), "cancel") {
		t.Fatalf("expected a cancellation reason in the run error, got %q", run.ErrorMessage)
	}
	if _, ok := app.pipelines[projectID]; ok && app.pipelines[projectID].Running() {
		t.Fatal("pipeline still running after stop")
	}
}
