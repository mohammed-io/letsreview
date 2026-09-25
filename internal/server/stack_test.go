package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

func getStack[T any](t *testing.T, handler http.Handler, path string) T {
	t.Helper()
	return getJSON[T](t, handler, path)
}

func TestChangeStackOverviewFallback(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	overview := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/overview")
	pr, _ := overview["pr"].(map[string]any)
	if pr == nil || pr["repo"] != filepath.Base(repo) {
		t.Fatalf("expected pr identity from repo dir, got %#v", overview["pr"])
	}
	layers, _ := overview["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("expected single fallback layer, got %d", len(layers))
	}
	layer, _ := layers[0].(map[string]any)
	if layer["title"] != "All changes" {
		t.Fatalf("expected All changes layer, got %#v", layer["title"])
	}
	files, _ := layer["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected 1 file in layer, got %d", len(files))
	}
	// Summaries carry metadata but no diff text.
	file, _ := files[0].(map[string]any)
	if d, _ := file["diff"].(string); d != "" {
		t.Fatalf("overview layer file should carry no diff text, got %q", d)
	}
	stats, _ := overview["overviewStats"].(map[string]any)
	if stats == nil {
		t.Fatal("expected overviewStats")
	}
}

func TestChangeStackLayerEndpointServesRawDiff(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	payload := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/layers/1")
	layer, _ := payload["layer"].(map[string]any)
	if layer == nil {
		t.Fatalf("expected layer payload, got %#v", payload)
	}
	files, _ := layer["files"].([]any)
	file, _ := files[0].(map[string]any)
	diff, _ := file["diff"].(string)
	if diff == "" {
		t.Fatalf("expected raw diff on layer file, got %#v", file)
	}
	if !strings.Contains(diff, "+func added() bool { return true }") {
		t.Fatalf("expected the added line in the raw diff, got %q", diff)
	}
	if _, hasSections := file["sections"]; hasSections {
		t.Fatalf("sections must not ship anymore — the frontend parses the raw diff")
	}

	missing := httptest.NewRequest(http.MethodGet, scope(t, app)+"/change-stack/layers/99", nil)
	mrec := httptest.NewRecorder()
	app.Handler().ServeHTTP(mrec, missing)
	if mrec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown layer, got %d", mrec.Code)
	}
}

func TestChangeStackRevisionChangesWithDiff(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	first := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/revision")["revision"].(string)
	second := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/revision")["revision"].(string)
	if first == "" || first != second {
		t.Fatalf("expected stable revision, got %q then %q", first, second)
	}

	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	third := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/revision")["revision"].(string)
	if third == first {
		t.Fatal("expected revision to change after edit")
	}
}

func TestChangeStackWithLayersJSON(t *testing.T) {
	repo := makeRepo(t)
	layersPath := filepath.Join(t.TempDir(), "layers-output.json")
	body := `{
		"layers": [{
			"id": 1,
			"title": "Harden the value function",
			"description": "Changed the return value.",
			"files": [{"path": "main.go", "status": "modified", "added": 1, "deleted": 1, "summary": "Returns 2."}]
		}],
		"overview": {"totals": {"files": 1, "added": 1, "removed": 1}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`
	if err := os.WriteFile(layersPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	app, err := New(repo, WithLayersJSON(layersPath))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	overview := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/overview")
	layers, _ := overview["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("expected 1 layer from JSON, got %d", len(layers))
	}
	layer, _ := layers[0].(map[string]any)
	if layer["title"] != "Harden the value function" {
		t.Fatalf("unexpected layer title: %#v", layer["title"])
	}
	summary, _ := overview["summary"].(map[string]any)
	// The model's domain-language summary wins, closed with the scope.
	if summary["whatChanged"] != "w Across 1 file in 1 layer." {
		t.Fatalf("expected summary from JSON, got %#v", summary)
	}
}

func TestChangeStackLayersJSONCoverageLayer(t *testing.T) {
	repo := makeRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "extra.txt"), []byte("new content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "git", "add", "extra.txt")
	layersPath := filepath.Join(t.TempDir(), "layers-output.json")
	body := `{"layers": [{"id": 3, "title": "Only main", "description": "d", "files": [{"path": "main.go", "status": "modified", "added": 1, "deleted": 1, "summary": ""}]}], "overview": {"totals": {"files": 1, "added": 1, "removed": 1}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}}`
	if err := os.WriteFile(layersPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	app, err := New(repo, WithLayersJSON(layersPath))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	overview := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/overview")
	layers, _ := overview["layers"].([]any)
	if len(layers) != 2 {
		t.Fatalf("expected coverage layer, got %d layers", len(layers))
	}
	last, _ := layers[1].(map[string]any)
	if last["title"] != "Additional changes" {
		t.Fatalf("expected Additional changes layer, got %#v", last["title"])
	}
	if files, _ := last["files"].([]any); len(files) != 1 {
		t.Fatalf("expected extra.txt in coverage layer, got %#v", files)
	}
}

func TestChangeStackBlastShape(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	blast := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/blast")
	stats, _ := blast["stats"].([]any)
	nodes, _ := blast["nodes"].([]any)
	edges, _ := blast["edges"].([]any)
	if len(stats) != 4 || len(nodes) != 1 {
		t.Fatalf("unexpected blast shape: %d stats, %d nodes", len(stats), len(nodes))
	}
	if edges == nil {
		t.Fatal("expected edges array (possibly empty)")
	}
	first, _ := nodes[0].(map[string]any)
	if first["kind"] != "layer" || !strings.Contains(first["id"].(string), "1") {
		t.Fatalf("expected synthesized layer node, got %#v", first)
	}
}

func TestChangeStackProjectScopedEndpoints(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	projectID := projectID(repo)

	overview := getStack[map[string]any](t, app.Handler(), "/api/projects/"+projectID+"/change-stack/overview")
	if overview["pr"] == nil {
		t.Fatal("expected project-scoped overview")
	}
	layer := getStack[map[string]any](t, app.Handler(), "/api/projects/"+projectID+"/change-stack/layers/1")
	if layer["layer"] == nil {
		t.Fatal("expected project-scoped layer payload")
	}
}

func TestChangeStackWithBaseRef(t *testing.T) {
	repo := makeRepo(t)
	// Commit the working changes, branch, and add a commit on the branch so
	// main...feature carries the change while the working tree stays clean.
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "second")
	run(t, repo, "git", "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "branch.txt"), []byte("from the branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "branch commit")

	app, err := New(repo, WithBaseRef("main...HEAD"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	overview := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/overview")
	pr, _ := overview["pr"].(map[string]any)
	if pr["title"] != "Branch review" {
		t.Fatalf("expected branch review title, got %#v", pr["title"])
	}
	layers, _ := overview["layers"].([]any)
	layer, _ := layers[0].(map[string]any)
	files, _ := layer["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected only the branch file, got %d", len(files))
	}
	file, _ := files[0].(map[string]any)
	if file["path"] != "branch.txt" {
		t.Fatalf("expected branch.txt in review, got %#v", file["path"])
	}
}

func TestChangeStackFilesEndpointServesFullDiffsBulk(t *testing.T) {
	repo := makeRepo(t)
	app, err := New(repo)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	payload := getStack[map[string]any](t, app.Handler(), scope(t, app)+"/change-stack/files")
	files, _ := payload["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("expected 1 file in bulk payload, got %d", len(files))
	}
	file, _ := files[0].(map[string]any)
	diff, _ := file["diff"].(string)
	if diff == "" || !strings.Contains(diff, "+func added() bool { return true }") {
		t.Fatalf("bulk files must carry the full raw diff, got %q", diff)
	}
}

func TestRetitlePendingCatchAll(t *testing.T) {
	stack := &changestack.Stack{Layers: []changestack.Layer{
		{ID: 1, Title: "Video library", ShortTitle: "Video…"},
		{ID: 2, Title: "Additional changes", ShortTitle: "Additional changes", Description: "old"},
	}}
	retitlePendingCatchAll(stack)
	if stack.Layers[1].Title != "All changes" || stack.Layers[1].ShortTitle != "All changes" {
		t.Fatalf("catch-all not retitled: %+v", stack.Layers[1])
	}
	if stack.Layers[0].Title != "Video library" {
		t.Fatalf("real layer must keep its title: %+v", stack.Layers[0])
	}
}

func TestLayersReadyForStaticFile(t *testing.T) {
	repo := makeRepo(t)
	layersPath := filepath.Join(t.TempDir(), "layers-output.json")
	if err := os.WriteFile(layersPath, []byte(`{"layers":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := New(repo, WithLayersJSON(layersPath))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	// No pipeline history: a static file counts as ready.
	if !app.layersReadyFor(onlyProjectID(t, app), layersPath, "abc") {
		t.Fatal("static layers file should count as ready")
	}
	// A missing file is never ready.
	if app.layersReadyFor(onlyProjectID(t, app), filepath.Join(t.TempDir(), "missing.json"), "abc") {
		t.Fatal("missing layers file must not count as ready")
	}
}
