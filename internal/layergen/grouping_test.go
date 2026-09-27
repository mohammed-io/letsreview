package layergen

// Test-attachment enforcement: test files belong beside the behavior they
// verify, never in a test-only bucket. The layering model groups bare paths
// in independent batches, so all "e2e/*.spec.ts" look alike and collapse
// into one "End-to-End Integration Testing" layer. Go reattaches them
// deterministically by path and name affinity.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

func TestIsTestPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"e2e/finalization.spec.ts", true},
		{"src/a.test.tsx", true},
		{"src/a.spec.ts", true},
		{"pkg/foo_test.go", true},
		{"__tests__/render.test.js", true},
		{"tests/test_api.py", true},
		{"spec/models/user_spec.rb", true},
		{"test_login.py", true},
		{"src/a.ts", false},
		{"src/testing-utils.ts", false},
		{"src/contest.ts", false},
		{"src/latest.ts", false},
		{"src/prototype.tsx", false},
		{"e2e/fixtures/seed.json", true}, // test-support data travels with tests
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := isTestPath(tt.path); got != tt.want {
				t.Fatalf("isTestPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func testManifest(paths ...string) DiffManifest {
	m := DiffManifest{}
	for i, p := range paths {
		m.Files = append(m.Files, ManifestFile{ID: "file-" + itoa(i+1), Path: p})
	}
	return m
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return "1" + string(rune('0'+i-10))
}

func layerTitles(g GroupingOutput) []string {
	out := make([]string, 0, len(g.Layers))
	for _, l := range g.Layers {
		out = append(out, l.Title)
	}
	return out
}

func layerPaths(g GroupingOutput, title string) []string {
	for _, l := range g.Layers {
		if l.Title == title {
			out := make([]string, 0, len(l.Files))
			for _, f := range l.Files {
				out = append(out, f.ID)
			}
			return out
		}
	}
	return nil
}

func TestAttachTestsToBehavior(t *testing.T) {
	m := testManifest(
		"e2e/finalization.spec.ts", // file-1
		"app/video/finalize.ts",    // file-2
		"app/share/link.ts",        // file-3
	)
	g := GroupingOutput{
		Layers: []GroupingLayer{
			{Title: "End-to-End Integration Testing", Files: []GroupingFile{{ID: "file-1"}}},
			{Title: "Video Finalization and Export", Files: []GroupingFile{{ID: "file-2"}}},
			{Title: "Sharing and Access Control", Files: []GroupingFile{{ID: "file-3"}}},
		},
	}
	moved := attachTestsToBehavior(m, &g)
	if moved != 1 {
		t.Fatalf("expected 1 move, got %d", moved)
	}
	if titles := layerTitles(g); len(titles) != 2 || titles[0] != "Video Finalization and Export" || titles[1] != "Sharing and Access Control" {
		t.Fatalf("test bucket must dissolve, order kept: %v", titles)
	}
	if ids := layerPaths(g, "Video Finalization and Export"); len(ids) != 2 || ids[0] != "file-2" || ids[1] != "file-1" {
		t.Fatalf("spec must land beside its behavior: %v", ids)
	}
	if err := ValidateGrouping(m, g); err != nil {
		t.Fatalf("exactly-once violated after attach: %v", err)
	}
}

func TestAttachTestsKeepsUnaffined(t *testing.T) {
	m := testManifest(
		"scripts/ci-helper.test.sh", // file-1: shares nothing
		"app/video/finalize.ts",     // file-2
	)
	g := GroupingOutput{
		Layers: []GroupingLayer{
			{Title: "Continuous Integration Tests", Files: []GroupingFile{{ID: "file-1"}}},
			{Title: "Video Finalization and Export", Files: []GroupingFile{{ID: "file-2"}}},
		},
	}
	if moved := attachTestsToBehavior(m, &g); moved != 0 {
		t.Fatalf("unaffined test must stay, moved %d", moved)
	}
	if len(g.Layers) != 2 {
		t.Fatalf("layers must be untouched: %v", layerTitles(g))
	}
}

func TestAttachTestsReunitesColocated(t *testing.T) {
	m := testManifest(
		"src/player/controls.ts",      // file-1
		"src/player/controls.test.ts", // file-2, misplaced by the model
	)
	g := GroupingOutput{
		Layers: []GroupingLayer{
			{Title: "Video Player and Playback Controls", Files: []GroupingFile{{ID: "file-1"}}},
			{Title: "Unit Tests", Files: []GroupingFile{{ID: "file-2"}}},
		},
	}
	if moved := attachTestsToBehavior(m, &g); moved != 1 {
		t.Fatalf("expected 1 move, got %d", moved)
	}
	if titles := layerTitles(g); len(titles) != 1 || titles[0] != "Video Player and Playback Controls" {
		t.Fatalf("emptied test bucket must drop: %v", titles)
	}
}

func TestAttachTestsStaysInPlausibleLayer(t *testing.T) {
	// share-links.test.ts sits in the Share Links layer: another layer
	// with a weak token hit must not yank it on a tie or less.
	m := testManifest(
		"src/server/routes/share-links.ts", // file-1
		"tests/share-links.test.ts",        // file-2
		"app/ui/overlay.ts",                // file-3
	)
	g := GroupingOutput{
		Layers: []GroupingLayer{
			{Title: "Share Links and Static Token Access", Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}}},
			{Title: "Application Shell and Shared UI", Files: []GroupingFile{{ID: "file-3"}}},
		},
	}
	if moved := attachTestsToBehavior(m, &g); moved != 0 {
		t.Fatalf("plausibly placed test must stay, moved %d", moved)
	}
	if len(g.Layers) != 2 || len(g.Layers[0].Files) != 2 {
		t.Fatalf("layers must be untouched: %v", layerTitles(g))
	}
}

func TestBackfillMissingFiles(t *testing.T) {
	t.Run("creates additional changes", func(t *testing.T) {
		m := testManifest("a.ts", "b.ts", "c.ts")
		g := GroupingOutput{Layers: []GroupingLayer{
			{Title: "Real work", Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}}},
		}}
		placed := backfillMissingFiles(m, &g)
		if len(placed) != 1 || placed[0] != "file-3" {
			t.Fatalf("expected file-3 placed, got %v", placed)
		}
		if len(g.Layers) != 2 || g.Layers[1].Title != "Additional changes" {
			t.Fatalf("catch-all must be created last: %v", layerTitles(g))
		}
		if err := ValidateGrouping(m, g); err != nil {
			t.Fatalf("coverage must hold after backfill: %v", err)
		}
	})

	t.Run("merges into existing catch-all", func(t *testing.T) {
		m := testManifest("a.ts", "b.ts", "c.ts")
		g := GroupingOutput{Layers: []GroupingLayer{
			{Title: "Real work", Files: []GroupingFile{{ID: "file-1"}}},
			{Title: "additional CHANGES", Files: []GroupingFile{{ID: "file-2"}}},
		}}
		if placed := backfillMissingFiles(m, &g); len(placed) != 1 {
			t.Fatalf("expected 1 placed, got %v", placed)
		}
		if len(g.Layers) != 2 || len(g.Layers[1].Files) != 2 {
			t.Fatalf("must merge into the existing catch-all: %+v", g.Layers)
		}
	})

	t.Run("nothing missing is a no-op", func(t *testing.T) {
		m := testManifest("a.ts")
		g := GroupingOutput{Layers: []GroupingLayer{
			{Title: "Real work", Files: []GroupingFile{{ID: "file-1"}}},
		}}
		if placed := backfillMissingFiles(m, &g); len(placed) != 0 {
			t.Fatalf("expected no-op, got %v", placed)
		}
		if len(g.Layers) != 1 {
			t.Fatalf("layers must be untouched: %v", layerTitles(g))
		}
	})
}

func TestDecodeDiagrams(t *testing.T) {
	valid := `{"diagrams": [{"layerId": 3, "diagrams": [{"title": "Share link flow", "participants": ["Client", "Server"], "messages": [{"from": 0, "to": 1, "label": "Fetch the link"}]}]}]}`
	ids := map[int]bool{3: true, 5: true}
	got, err := DecodeDiagrams([]byte(valid), ids)
	if err != nil {
		t.Fatalf("valid diagrams rejected: %v", err)
	}
	if len(got) != 1 || got[0].LayerID != 3 || got[0].Diagrams[0].Title != "Share link flow" {
		t.Fatalf("unexpected decode: %+v", got)
	}
	cases := []struct {
		name string
		body string
	}{
		{"unknown layer", `{"diagrams": [{"layerId": 9, "diagrams": [{"title": "T", "participants": ["A", "B"], "messages": [{"from": 0, "to": 1, "label": "L"}]}]}]}`},
		{"empty diagrams array", `{"diagrams": [{"layerId": 3, "diagrams": []}]}`},
		{"too few participants", `{"diagrams": [{"layerId": 3, "diagrams": [{"title": "T", "participants": ["A"], "messages": [{"from": 0, "to": 0, "label": "L"}]}]}]}`},
		{"index out of range", `{"diagrams": [{"layerId": 3, "diagrams": [{"title": "T", "participants": ["A", "B"], "messages": [{"from": 0, "to": 5, "label": "L"}]}]}]}`},
		{"duplicate layer", `{"diagrams": [{"layerId": 3, "diagrams": [{"title": "A", "participants": ["A", "B"], "messages": [{"from": 0, "to": 1, "label": "L"}]}]}, {"layerId": 3, "diagrams": [{"title": "B", "participants": ["A", "B"], "messages": [{"from": 0, "to": 1, "label": "L"}]}]}]}`},
		{"not json", `no json here`},
		// QALAMIO-53: an unmarked empty top-level array fails.
		{"unmarked empty", `{"diagrams": []}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeDiagrams([]byte(tc.body), ids); err == nil {
				t.Fatalf("expected rejection for %s", tc.name)
			}
		})
	}
	// Explicit empty marker is the only empty shape that decodes.
	marked, err := DecodeDiagrams([]byte(`{"diagrams": [], "empty": true}`), ids)
	if err != nil || len(marked) != 0 {
		t.Fatalf("explicit empty marker must decode: %v", err)
	}
}
func TestLayerDiffSectionsBucketByLayer(t *testing.T) {
	m := testManifest("a.ts", "b.ts", "gone.ts")
	g := GroupingOutput{Layers: []GroupingLayer{
		{Title: "Work", Description: "Does things.", Files: []GroupingFile{{ID: "file-1"}, {ID: "file-3"}}},
		{Title: "Other", Description: "Other things.", Files: []GroupingFile{{ID: "file-2"}}},
	}}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("diff --git a/a.ts b/a.ts\n+++ b/a.ts\n@@ -0,0 +1,1 @@\n+x\n" +
		"diff --git a/b.ts b/b.ts\n+++ b/b.ts\n@@ -0,0 +1,1 @@\n+y\n")
	out := layerDiffSections(raw, hydrated)
	for _, want := range []string{"## Layer 1: Work", "## Layer 2: Other", "+x", "+y", "gone.ts", "elided by the context budget"} {
		if !strings.Contains(out, want) {
			t.Fatalf("sections missing %q:\n%s", want, out)
		}
	}
	// Sections must sit under their own layer, not leak across.
	workIdx := strings.Index(out, "## Layer 1")
	otherIdx := strings.Index(out, "## Layer 2")
	if strings.Index(out, "+y") < otherIdx || strings.Index(out, "+x") > otherIdx {
		t.Fatalf("diff sections leaked across layers:\n%s", out)
	}
	_ = workIdx
}

func TestMarshalMergedCarriesLayerDiagrams(t *testing.T) {
	diags := []changestack.LayerDiagramsIn{{
		LayerID: 2,
		Diagrams: []changestack.DiagramDetailIn{{
			Title:        "Share link flow",
			Participants: []string{"Client", "Server"},
			Messages:     []changestack.DiagramMessageIn{{From: 0, To: 1, Label: "Fetch the link"}},
		}},
	}}
	raw, err := marshalMerged(&changestack.SecurityOutput{}, &changestack.ReviewOutput{}, diags)
	if err != nil {
		t.Fatal(err)
	}
	var merged changestack.FindingsJSON
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	if len(merged.Diagrams) != 1 || merged.Diagrams[0].LayerID != 2 ||
		merged.Diagrams[0].Diagrams[0].Messages[0].Label != "Fetch the link" {
		t.Fatalf("layer diagrams lost in merge: %+v", merged.Diagrams)
	}
	// Without layer diagrams the security pass shape survives untouched.
	raw, err = marshalMerged(&changestack.SecurityOutput{}, &changestack.ReviewOutput{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	merged = changestack.FindingsJSON{}
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	if len(merged.Diagrams) != 0 {
		t.Fatalf("expected no diagrams, got %+v", merged.Diagrams)
	}
}
