package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// inputsResponse mirrors the GET .../pipeline/inputs payload.
type inputsResponse struct {
	Pass        string `json:"pass"`
	RunID       string `json:"runId"`
	State       string `json:"state"`
	Invocations []struct {
		Invocation int      `json:"invocation"`
		Bin        string   `json:"bin"`
		Args       []string `json:"args"`
		Dir        string   `json:"dir"`
		Prompt     string   `json:"prompt"`
		Files      []struct {
			Name      string `json:"name"`
			Size      int    `json:"size"`
			Truncated bool   `json:"truncated"`
			Content   string `json:"content"`
		} `json:"files"`
	} `json:"invocations"`
}

func getInputs(t *testing.T, app *Server, projectID, pass string) (int, inputsResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, scopedPath(projectID, "/change-stack/pipeline/inputs")+"?pass="+pass, nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	var out inputsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode inputs response (%d): %v: %s", rec.Code, err, rec.Body.String())
	}
	return rec.Code, out
}

// After a fake-runner run the inputs endpoint answers with every captured
// invocation: the full rendered prompt, the staged payload files with
// content, and the (fake-empty) command line.
func TestPipelineInputsEndpointRoundTrip(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	projectID := onlyProjectID(t, app)

	// Before any run: no run row → 404, same shape as the log endpoint.
	if code, _ := getInputs(t, app, projectID, "layers"); code != http.StatusNotFound {
		t.Fatalf("inputs without a run returned %d, want 404", code)
	}

	if _, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(nil, nil, nil, nil),
	}); err != nil {
		t.Fatalf("start pipeline: %v", err)
	}
	waitForRunState(t, app, store.RunSuccessful)

	// A pass that never started (pipeline failed at layers, so the
	// downstream passes never launched) answers 200 with an empty list —
	// the UI renders the collapsed section from first paint.
	{
		repo2 := makeRepo(t)
		app2 := newTestServer(t, repo2)
		pid2 := onlyProjectID(t, app2)
		runners := execPasses(nil, nil, nil, nil)
		runners[layergen.PassLayers] = failRunner{err: errors.New("layers boom")}
		if _, err := app2.StartPipeline(context.Background(), pid2, layergen.Options{
			OutDir:  filepath.Join(t.TempDir(), "pipe"),
			Timeout: 30 * time.Second,
			Exec:    runners,
		}); err != nil {
			t.Fatalf("start failing pipeline: %v", err)
		}
		waitForRunState(t, app2, store.RunErrored)
		code, empty := getInputs(t, app2, pid2, "security")
		if code != http.StatusOK {
			t.Fatalf("never-started pass returned %d, want 200", code)
		}
		if empty.RunID == "" || len(empty.Invocations) != 0 {
			t.Fatalf("expected empty invocation list, got %+v", empty)
		}
	}

	code, got := getInputs(t, app, projectID, "layers")
	if code != http.StatusOK {
		t.Fatalf("layers inputs returned %d", code)
	}
	if got.Pass != "layers" || got.RunID == "" {
		t.Fatalf("identity fields lost: %+v", got)
	}
	if len(got.Invocations) != 1 {
		t.Fatalf("expected 1 layers invocation, got %d", len(got.Invocations))
	}
	inv := got.Invocations[0]
	if inv.Invocation != 1 {
		t.Fatalf("invocation index = %d, want 1", inv.Invocation)
	}
	if !strings.Contains(inv.Prompt, sseLayersBodyMarker()) {
		t.Fatalf("prompt lost the staged index payload: %.120s", inv.Prompt)
	}
	if len(inv.Files) != 1 || inv.Files[0].Name != "layering-index.json" {
		t.Fatalf("layers files = %+v, want exactly layering-index.json", inv.Files)
	}
	if inv.Files[0].Content == "" || inv.Files[0].Truncated {
		t.Fatalf("index file content lost or misflagged: %+v", inv.Files[0])
	}

	// Validation matches the log endpoint: unknown pass → 400, unknown
	// project → 404.
	req := httptest.NewRequest(http.MethodGet, scopedPath(projectID, "/change-stack/pipeline/inputs")+"?pass=bogus", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus pass returned %d, want 400", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, scopedPath("nope", "/change-stack/pipeline/inputs")+"?pass=layers", nil)
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown project returned %d, want 404", rec.Code)
	}
}

// sseLayersBodyMarker names a substring the layers fake's prompt carries
// (the file index the pass stages inline for non-agy fakes).
func sseLayersBodyMarker() string { return "file-1" }

// The capture fires at invocation START: while the layers pass is blocked
// inside its harness call, its inputs are already persisted and served.
func TestPipelineInputsCaptureAtStart(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	projectID := onlyProjectID(t, app)

	gate := newGated(sseLayersBody)
	if _, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(gate, nil, nil, nil),
	}); err != nil {
		t.Fatalf("start pipeline: %v", err)
	}

	// Poll until the blocked pass reports its invocation — proving the
	// inputs are queryable mid-run.
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, got := getInputs(t, app, projectID, "layers")
		if code != http.StatusOK {
			t.Fatalf("inputs returned %d mid-run", code)
		}
		if len(got.Invocations) == 1 && got.Invocations[0].Prompt != "" {
			if !strings.Contains(got.Invocations[0].Prompt, sseLayersBodyMarker()) {
				t.Fatalf("captured prompt lost its payload: %.120s", got.Invocations[0].Prompt)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("inputs never appeared while the pass was blocked: %+v", got)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Close the gate: the pass completes normally with the capture already
	// on record (proven above).
	close(gate.gate)
	waitForRunState(t, app, store.RunSuccessful)
	// The final capture is unchanged by completion — immutable after start.
	_, got := getInputs(t, app, projectID, "layers")
	if len(got.Invocations) != 1 {
		t.Fatalf("post-run invocations = %d, want 1", len(got.Invocations))
	}
}
