package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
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
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	status := pipelineStatus(t, app.Handler(), "/api/change-stack/pipeline")
	if status["overall"] != "idle" {
		t.Fatalf("expected idle overall, got %v", status)
	}
	passes, _ := status["passes"].([]any)
	if len(passes) != 3 {
		t.Fatalf("expected 3 pending passes, got %v", status)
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
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/change-stack/pipeline/retry", strings.NewReader(`{"pass":"nope"}`))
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
	t.Setenv("LETREVIEW_DISABLE_OS_SANDBOX", "1")
	path := filepath.Join(t.TempDir(), "canned-agy.sh")
	script := "#!/bin/sh\n" +
		"if printf '%s' \"$*\" | grep -q 'coherent product capabilities'; then\n" +
		"  cat <<'LAYERS'\n```json\n" +
		`{"layers":[{"title":"Pipe layer","description":"d","files":[{"id":"file-1","summary":"s"}]}],"summary":"w"}` +
		"\n```\nLAYERS\n" +
		"elif printf '%s' \"$*\" | grep -q 'attacker-controlled inputs'; then\n" +
		"  cat <<'SEC'\n```json\n" +
		`{"security":{"concerns":[],"blast":{"stats":[],"nodes":[],"edges":[]}},"diagrams":[]}` +
		"\n```\nSEC\n" +
		"else\n" +
		"  cat <<'REV'\n```json\n" +
		`{"findings":[]}` +
		"\n```\nREV\n" +
		"fi\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPipelineRunsToDoneAndFeedsStack(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	projectID := app.defaultProjectID

	out := filepath.Join(t.TempDir(), "pipe")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     cannedAgent(t),
		Timeout: 30 * time.Second,
	})

	status := waitForOverall(t, app.Handler(), "/api/change-stack/pipeline", "done", 30*time.Second)
	for _, name := range []string{"layers", "security", "review"} {
		p := passByName(status, name)
		if p["status"] != "done" {
			t.Fatalf("expected %s done, got %v", name, p)
		}
	}

	// The generated layers artifact flows into the stack overview.
	overview := getStack[map[string]any](t, app.Handler(), "/api/change-stack/overview")
	layers, _ := overview["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("expected 1 generated layer, got %d", len(layers))
	}
	layer, _ := layers[0].(map[string]any)
	if layer["title"] != "Pipe layer" {
		t.Fatalf("expected generated layer title, got %#v", layer["title"])
	}
}

func TestPipelineFailureAndRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("relies on /bin/false")
	}
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	projectID := app.defaultProjectID

	out := filepath.Join(t.TempDir(), "pipe")
	failingAgent := filepath.Join(t.TempDir(), "failing-agy.sh")
	if err := os.WriteFile(failingAgent, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pipe := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out,
		Bin:     failingAgent,
		Timeout: 5 * time.Second,
	})
	if pipe == nil {
		t.Fatal("expected pipeline to start")
	}
	status := waitForOverall(t, app.Handler(), "/api/change-stack/pipeline", "failed", 15*time.Second)
	layers := passByName(status, "layers")
	if layers["status"] != "failed" || layers["error"] == "" {
		t.Fatalf("expected failed layers with error, got %v", layers)
	}

	// Retry while failed is accepted and re-attempts the pass. The retry runs
	// in the background, so wait for the second attempt to fail rather than
	// matching the stale first-attempt snapshot.
	req := httptest.NewRequest(http.MethodPost, "/api/change-stack/pipeline/retry", strings.NewReader(`{"pass":"layers"}`))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 retry, got %d: %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		status = pipelineStatus(t, app.Handler(), "/api/change-stack/pipeline")
		layers = passByName(status, "layers")
		if status["overall"] == "failed" && layers["attempt"] == float64(2) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for retried failure, last: %v", status)
		}
		time.Sleep(100 * time.Millisecond)
	}

	// A retry for a running pipeline is rejected with 409.
	sleepPath := filepath.Join(t.TempDir(), "sleep-agy.sh")
	if err := os.WriteFile(sleepPath, []byte("#!/bin/sh\nsleep 15\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(t.TempDir(), "pipe2")
	app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  out2,
		Bin:     sleepPath,
		Timeout: 60 * time.Second,
	})
	waitForOverall(t, app.Handler(), "/api/change-stack/pipeline", "running", 10*time.Second)
	req = httptest.NewRequest(http.MethodPost, "/api/change-stack/pipeline/retry", strings.NewReader(`{}`))
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 while running, got %d: %s", rec.Code, rec.Body.String())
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

	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	status := pipelineStatus(t, app.Handler(), "/api/change-stack/pipeline")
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

	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	status := pipelineStatus(t, app.Handler(), "/api/change-stack/pipeline")
	if status["overall"] != "done" {
		t.Fatalf("expected persisted overall done, got %v", status["overall"])
	}
	if _, present := status["stale"]; present {
		t.Fatalf("legacy state must not carry a stale key, got %v", status["stale"])
	}
}
