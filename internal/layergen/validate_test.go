package layergen

import (
	"strings"
	"testing"
)

func validGrouping() GroupingOutput {
	return GroupingOutput{
		Layers: []GroupingLayer{
			{Title: "Wire exit status", Description: "Runs the app and propagates exit status.", Files: []GroupingFile{
				{ID: "file-1", Summary: "Propagates the run exit status."},
			}},
			{Title: "Remove dead helpers", Description: "Deletes unused helpers.", Files: []GroupingFile{
				{ID: "file-2", Summary: "Deletes dead code."},
			}},
		},
		Summary: "Wires exit status and deletes dead helpers.",
	}
}

func TestValidateGroupingExactCoverage(t *testing.T) {
	m := fixtureManifest(t)
	if err := ValidateGrouping(m, validGrouping()); err != nil {
		t.Fatalf("exact coverage should pass: %v", err)
	}

	// Omitted file: file-2 removed from every layer.
	g := validGrouping()
	g.Layers = g.Layers[:1]
	if err := ValidateGrouping(m, g); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("omitted file must fail, got %v", err)
	}

	// Unknown id.
	g = validGrouping()
	g.Layers[1].Files[0].ID = "file-9"
	if err := ValidateGrouping(m, g); err == nil || !strings.Contains(err.Error(), "unknown file id") {
		t.Fatalf("unknown id must fail, got %v", err)
	}

	// Duplicate membership: same id in two layers.
	g = validGrouping()
	g.Layers[1].Files = append(g.Layers[1].Files, GroupingFile{ID: "file-1", Summary: "dup"})
	if err := ValidateGrouping(m, g); err == nil || !strings.Contains(err.Error(), "exactly one layer") {
		t.Fatalf("duplicate membership must fail, got %v", err)
	}
}

func TestDecodeGroupingRejectsBadShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty layers", `{"layers":[],"summary":"s"}`},
		{"layer without files", `{"layers":[{"title":"t","description":"d","files":[]}],"summary":"s"}`},
		{"empty file id", `{"layers":[{"title":"t","description":"d","files":[{"id":"","summary":"s"}]}],"summary":"s"}`},
		{"extra key", `{"layers":[{"title":"t","description":"d","files":[{"id":"file-1","summary":"s"}]}],"summary":"s","totals":{}}`},
		{"oversized title", `{"layers":[{"title":"` + strings.Repeat("x", 300) + `","description":"d","files":[{"id":"file-1","summary":"s"}]}],"summary":"s"}`},
		{"trailing json", `{"layers":[],"summary":"s"}{}`},
	}
	for _, tc := range cases {
		if _, err := DecodeGrouping([]byte(tc.raw)); err == nil {
			t.Fatalf("%s: expected rejection", tc.name)
		}
	}
	ok := `{"layers":[{"title":"t","description":"d","files":[{"id":"file-1","summary":"s"}]}],"summary":"s"}`
	if _, err := DecodeGrouping([]byte(ok)); err != nil {
		t.Fatalf("minimal valid grouping rejected: %v", err)
	}
}

func TestHydrateLayersJSONOverwritesDeterministicFields(t *testing.T) {
	m, err := BuildManifest(fixtureDiff + "diff --git a/go.sum b/go.sum\n--- a/go.sum\n+++ b/go.sum\n@@ -1,1 +1,2 @@\n old\n+new\n")
	if err != nil {
		t.Fatal(err)
	}
	g := GroupingOutput{
		Layers: []GroupingLayer{{
			Title:       "Everything",
			Description: "One layer.",
			Files: []GroupingFile{
				{ID: "file-1", Summary: "s1"},
				{ID: "file-2", Summary: "s2"},
				{ID: "file-3", Summary: "s3"},
			},
		}},
		Summary: "Mixed changes.",
	}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	if len(hydrated.Layers) != 1 || hydrated.Layers[0].ID != 1 {
		t.Fatalf("layer ids are Go-assigned in order: %+v", hydrated.Layers)
	}
	files := hydrated.Layers[0].Files
	if files[0].Path != "cmd/app.go" || files[0].Status != "modified" || files[0].Added != 3 || files[0].Deleted != 0 {
		t.Fatalf("file facts must come from the manifest: %+v", files[0])
	}
	if files[1].Path != "old.go" || files[1].Status != "deleted" || files[1].Deleted != 2 {
		t.Fatalf("deleted file facts must come from the manifest: %+v", files[1])
	}
	if hydrated.Overview.Totals.Files != 3 || hydrated.Overview.Totals.Added != 4 || hydrated.Overview.Totals.Removed != 3 {
		t.Fatalf("totals must be manifest-computed: %+v", hydrated.Overview.Totals)
	}
	if hydrated.Overview.Summary.WhatChanged != "Mixed changes." {
		t.Fatalf("summary text is the model's one contribution: %q", hydrated.Overview.Summary.WhatChanged)
	}
	if hydrated.Overview.Summary.Risk != "" {
		t.Fatalf("risk is a preliminary/unknown state until the security pass, got %q", hydrated.Overview.Summary.Risk)
	}
	// Lockfile hint surfaces as a display suggestion, deterministic.
	if len(hydrated.GitIgnored) != 1 || hydrated.GitIgnored[0].Path != "go.sum" {
		t.Fatalf("lockfile hint missing: %+v", hydrated.GitIgnored)
	}
}
