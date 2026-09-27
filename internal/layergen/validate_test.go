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
	var warns []string
	collect := func(msg string) { warns = append(warns, msg) }
	g := validGrouping()
	ValidateGrouping(m, &g, collect)
	if len(warns) != 0 {
		t.Fatalf("exact coverage should warn nothing, got %v", warns)
	}

	// Unknown id: dropped with a warning; the layer it belonged to held
	// only that id, so it is pruned as empty too.
	g = validGrouping()
	g.Layers[1].Files[0].ID = "file-9"
	ValidateGrouping(m, &g, collect)
	if len(warns) != 2 || !strings.Contains(warns[0], `unknown file id "file-9"`) || !strings.Contains(warns[1], "dropped empty layer") {
		t.Fatalf("unknown id must warn and prune, got %v", warns)
	}
	if len(g.Layers) != 1 || g.Layers[0].Title != "Wire exit status" {
		t.Fatalf("pruned grouping must keep the valid layer, got %v", g.Layers)
	}

	// Duplicate membership: first layer wins, duplicate dropped with a warning.
	warns = nil
	g = validGrouping()
	g.Layers[1].Files = append(g.Layers[1].Files, GroupingFile{ID: "file-1", Summary: "dup"})
	ValidateGrouping(m, &g, collect)
	if len(warns) != 1 || !strings.Contains(warns[0], "duplicate membership") {
		t.Fatalf("duplicate membership must warn, got %v", warns)
	}
	if len(g.Layers[1].Files) != 1 || g.Layers[1].Files[0].ID != "file-2" {
		t.Fatalf("duplicate must be dropped from the later layer, got %v", g.Layers[1].Files)
	}

	// Empty id entries and emptied layers are pruned with warnings.
	warns = nil
	g = validGrouping()
	g.Layers[0].Files = append(g.Layers[0].Files, GroupingFile{})
	ValidateGrouping(m, &g, collect)
	if len(warns) != 1 || !strings.Contains(warns[0], "empty id") {
		t.Fatalf("empty id must warn, got %v", warns)
	}

	// Everything unknown: every layer prunes away; omissions are backfill's
	// job, not validation's.
	warns = nil
	g = GroupingOutput{Layers: []GroupingLayer{
		{Title: "Ghosts", Description: "Only unknown ids.", Files: []GroupingFile{{ID: "file-9"}}},
	}}
	ValidateGrouping(m, &g, collect)
	if len(g.Layers) != 0 || len(warns) != 2 {
		t.Fatalf("unknown-only grouping must prune clean, got layers=%d warns=%v", len(g.Layers), warns)
	}
}

func TestDecodeGroupingRejectsBadShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"empty layers", `{"layers":[],"summary":"s"}`},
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
	m, err := BuildManifest(fixtureDiff + "diff --git a/go.sum b/go.sum\n--- a/go.sum\n+++ b/go.sum\n@@ -1,1 +1,1 @@\n-old\n+new\n")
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
