package layergen

import (
	"encoding/json"
	"strings"
	"testing"
)

const sketchTestDiff = `diff --git a/src/a.ts b/src/a.ts
index 1111111..2222222 100644
--- a/src/a.ts
+++ b/src/a.ts
@@ -1,4 +1,6 @@
 const x = 1;
+const y = 2;
+const z = 3;
 function f() {
-  return x;
+  return x + y + z;
 }
diff --git a/dist/bundle.js b/dist/bundle.js
index 3333333..4444444 100644
--- a/dist/bundle.js
+++ b/dist/bundle.js
@@ -1,2 +1,3 @@
 var a=1;
+var b=2;
 var c=3;
`

func TestHunkSketchRangesAndLines(t *testing.T) {
	m, err := BuildManifest(sketchTestDiff)
	if err != nil {
		t.Fatal(err)
	}
	var sketches []struct {
		ID    string `json:"id"`
		Hunks []struct {
			Range []int    `json:"range"`
			Lines []string `json:"lines"`
		} `json:"hunks"`
	}
	if err := json.Unmarshal(hunkSketchJSON(sketchTestDiff, m), &sketches); err != nil {
		t.Fatal(err)
	}
	if len(sketches) != 2 {
		t.Fatalf("expected 2 sketches, got %d", len(sketches))
	}
	a := sketches[0]
	if len(a.Hunks) != 1 {
		t.Fatalf("expected 1 hunk sketch, got %d", len(a.Hunks))
	}
	if a.Hunks[0].Range[0] != 1 || a.Hunks[0].Range[1] != 6 {
		t.Fatalf("unexpected range %v", a.Hunks[0].Range)
	}
	if len(a.Hunks[0].Lines) != 4 {
		t.Fatalf("expected 4 changed lines, got %v", a.Hunks[0].Lines)
	}
	if !strings.HasPrefix(a.Hunks[0].Lines[0], "+") || !strings.HasPrefix(a.Hunks[0].Lines[2], "-") {
		t.Fatalf("changed lines must carry +/- marks: %v", a.Hunks[0].Lines)
	}
	// Generated sections carry no sketch.
	if len(sketches[1].Hunks) != 0 {
		t.Fatalf("generated file must have an empty sketch, got %v", sketches[1].Hunks)
	}
}

func TestHunkSketchTruncatesLongHunks(t *testing.T) {
	var b strings.Builder
	b.WriteString("diff --git a/big.ts b/big.ts\n--- a/big.ts\n+++ b/big.ts\n@@ -1,2 +1,40 @@\n ctx\n")
	for i := 0; i < 30; i++ {
		b.WriteString("+added line\n")
	}
	raw := b.String()
	m, err := BuildManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	var sketches []struct {
		Hunks []struct {
			Lines     []string `json:"lines"`
			MoreLines int      `json:"moreLines"`
		} `json:"hunks"`
	}
	if err := json.Unmarshal(hunkSketchJSON(raw, m), &sketches); err != nil {
		t.Fatal(err)
	}
	h := sketches[0].Hunks[0]
	if len(h.Lines) != maxSketchLinesPerHunk {
		t.Fatalf("expected %d sketched lines, got %d", maxSketchLinesPerHunk, len(h.Lines))
	}
	if h.MoreLines != 30-maxSketchLinesPerHunk {
		t.Fatalf("expected moreLines marker, got %+v", h)
	}
}

func TestHunkSketchSkipsNoiseFiles(t *testing.T) {
	raw := `diff --git a/debug.log b/debug.log
--- a/debug.log
+++ b/debug.log
@@ -1,2 +1,3 @@
 a
+b
 c
diff --git a/src/a.ts b/src/a.ts
--- a/src/a.ts
+++ b/src/a.ts
@@ -1,2 +1,3 @@
 a
+b
 c
`
	m, err := BuildManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	var sketches []struct {
		ID    string     `json:"id"`
		Hunks []struct{} `json:"hunks"`
	}
	if err := json.Unmarshal(hunkSketchJSON(raw, m), &sketches); err != nil {
		t.Fatal(err)
	}
	if len(sketches) != 2 {
		t.Fatalf("expected 2 sketches, got %d", len(sketches))
	}
	if len(sketches[0].Hunks) != 0 {
		t.Fatal("log files must carry an empty sketch")
	}
	if len(sketches[1].Hunks) != 1 {
		t.Fatal("source files must keep their sketch")
	}
}

func TestSanitizeHunkSummaries(t *testing.T) {
	m := DiffManifest{Files: []ManifestFile{
		{ID: "file-1", Path: "a.ts", NewAnchors: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}},
	}}
	g := GroupingOutput{Layers: []GroupingLayer{{Title: "L", Files: []GroupingFile{{
		ID:      "file-1",
		Summary: "s",
		Summaries: []HunkSummaryIn{
			{Lines: [2]int{2, 4}, Severity: "high", Text: "kept"},
			{Lines: [2]int{2, 4}, Severity: "bogus", Text: "bad severity"},
			{Lines: [2]int{50, 60}, Severity: "low", Text: "out of range"},
			{Lines: [2]int{5, 5}, Severity: "medium", Text: ""},
		},
	}}}}}
	var notes []string
	if err := sanitizeFileSummaries(m, g.Layers[0].Files, "describe", func(s string) { notes = append(notes, s) }); err != nil {
		t.Fatal(err)
	}
	kept := g.Layers[0].Files[0].Summaries
	if len(kept) != 1 || kept[0].Text != "kept" {
		t.Fatalf("expected only the valid summary kept, got %+v", kept)
	}
	if len(notes) != 4 {
		t.Fatalf("expected 3 drop notes plus a coverage note, got %v", notes)
	}
	if !strings.HasSuffix(notes[3], "carry hunk summaries") {
		t.Fatalf("expected coverage note last, got %v", notes)
	}
}

func TestSanitizeHunkSummariesUnknownFileFails(t *testing.T) {
	m := DiffManifest{Files: []ManifestFile{{ID: "file-1", Path: "a.ts"}}}
	g := GroupingOutput{Layers: []GroupingLayer{{Title: "L", Files: []GroupingFile{{
		ID:        "file-9",
		Summary:   "s",
		Summaries: []HunkSummaryIn{{Lines: [2]int{1, 1}, Severity: "low", Text: "x"}},
	}}}}}
	if err := sanitizeFileSummaries(m, g.Layers[0].Files, "describe", func(string) {}); err == nil {
		t.Fatal("summaries for an unknown file must fail the pass")
	}
}

func TestHydrateCarriesHunkSummaries(t *testing.T) {
	m, err := BuildManifest(sketchTestDiff)
	if err != nil {
		t.Fatal(err)
	}
	g := GroupingOutput{
		Layers: []GroupingLayer{{
			Title:       "L",
			Description: "d",
			Files: []GroupingFile{{
				ID:      "file-1",
				Summary: "s",
				Summaries: []HunkSummaryIn{
					{Lines: [2]int{2, 3}, Severity: "medium", Text: "Adds y and z."},
				},
			}},
		}},
		Summary: "s",
	}
	var notes []string
	if err := sanitizeFileSummaries(m, g.Layers[0].Files, "describe", func(s string) { notes = append(notes, s) }); err != nil {
		t.Fatal(err)
	}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	got := hydrated.Layers[0].Files[0].HunkSummaries
	if len(got) != 1 || got[0].Start != 2 || got[0].End != 3 || got[0].Severity != "medium" || got[0].Text != "Adds y and z." {
		t.Fatalf("hunk summaries must hydrate verbatim: %+v", got)
	}
}

func TestDecodeDescribe(t *testing.T) {
	raw := []byte(`{"files":[{"id":"file-1","summary":"one line","summaries":[{"lines":[2,4],"severity":"high","text":"kept"}]}],"summary":"First sentence. Second sentence."}`)
	d, err := DecodeDescribe(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Files) != 1 || d.Files[0].ID != "file-1" || len(d.Files[0].Summaries) != 1 {
		t.Fatalf("unexpected decode: %+v", d)
	}
	for _, bad := range []string{
		`{"files":[],"summary":"s"}`,
		`{"files":[{"id":"","summary":"s"}],"summary":"s"}`,
		`{"files":[{"id":"file-1"}],"summary":""}`,
		`{"files":[{"id":"file-1"}],"summary":"s","bogus":1}`,
		`{"files":[{"id":"file-1"}]}`,
		`not json`,
		// QALAMIO-53: zero hunk summaries without the marker fails;
		// key drift ("summaries" instead of "summaries" content) is the
		// silent-empty shape this contract exists to catch.
		`{"files":[{"id":"file-1","summary":"one line"}],"summary":"s"}`,
		`{"files":[{"id":"file-1","summary":"one line","summaries":[]}],"summary":"s"}`,
	} {
		if _, err := DecodeDescribe([]byte(bad)); err == nil {
			t.Fatalf("expected rejection of %q", bad)
		}
	}
	// Explicit empty marker is the only zero-summaries shape that decodes.
	marked, err := DecodeDescribe([]byte(`{"files":[{"id":"file-1","summary":"one line"}],"summary":"s","empty":true}`))
	if err != nil || !marked.Empty {
		t.Fatalf("explicit empty marker must decode: %v", err)
	}
}

func TestApplyDescribeOutput(t *testing.T) {
	m, err := BuildManifest(sketchTestDiff)
	if err != nil {
		t.Fatal(err)
	}
	g := GroupingOutput{Layers: []GroupingLayer{{
		Title: "L", Description: "d",
		Files: []GroupingFile{{ID: "file-1"}},
	}}}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	base, err := json.Marshal(hydrated)
	if err != nil {
		t.Fatal(err)
	}
	d := DescribeOutput{
		Files: []DescribeFile{{
			ID:      "file-1",
			Summary: "one line",
			Summaries: []HunkSummaryIn{
				{Lines: [2]int{2, 3}, Severity: "medium", Text: "Adds y and z."},
			},
		}},
		Summary: "First sentence. Second sentence.",
	}
	var notes []string
	merged, err := ApplyDescribeOutput(base, m, d, func(s string) { notes = append(notes, s) })
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Layers []struct {
			Files []struct {
				Summary       string `json:"summary"`
				HunkSummaries []struct {
					Start    int    `json:"start"`
					End      int    `json:"end"`
					Severity string `json:"severity"`
					Text     string `json:"text"`
				} `json:"hunkSummaries"`
			} `json:"files"`
		} `json:"layers"`
		Overview struct {
			Summary struct {
				WhatChanged string `json:"whatChanged"`
			} `json:"summary"`
		} `json:"overview"`
	}
	if err := json.Unmarshal(merged, &out); err != nil {
		t.Fatal(err)
	}
	f := out.Layers[0].Files[0]
	if f.Summary != "one line" {
		t.Fatalf("one-line summary not applied: %+v", f)
	}
	if len(f.HunkSummaries) != 1 || f.HunkSummaries[0].Start != 2 || f.HunkSummaries[0].Text != "Adds y and z." {
		t.Fatalf("hunk summaries not applied: %+v", f)
	}
	if out.Overview.Summary.WhatChanged != "First sentence. Second sentence." {
		t.Fatalf("overview summary not applied: %q", out.Overview.Summary.WhatChanged)
	}
	// Unknown file ids fail the pass.
	d.Files = append(d.Files, DescribeFile{ID: "file-9", Summary: "x"})
	if _, err := ApplyDescribeOutput(base, m, d, func(string) {}); err == nil {
		t.Fatal("unknown file id must fail ApplyDescribeOutput")
	}
}

func TestDescribeContextJSON(t *testing.T) {
	m, err := BuildManifest(sketchTestDiff)
	if err != nil {
		t.Fatal(err)
	}
	g := GroupingOutput{Layers: []GroupingLayer{{
		Title: "L", Description: "d",
		Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}},
	}}}
	hydrated, err := HydrateLayersJSON(m, g)
	if err != nil {
		t.Fatal(err)
	}
	raw := sketchTestDiff
	var ctx []struct {
		ID         string `json:"id"`
		Layer      int    `json:"layer"`
		LayerTitle string `json:"layerTitle"`
		Hunks      []struct {
			Range [2]int   `json:"range"`
			Lines []string `json:"lines"`
		} `json:"hunks"`
	}
	if err := json.Unmarshal(mustDescribeJSON(t, raw, m, hydrated), &ctx); err != nil {
		t.Fatal(err)
	}
	if len(ctx) != 2 || ctx[0].ID != "file-1" || ctx[0].Layer != 1 || ctx[0].LayerTitle != "L" {
		t.Fatalf("context lacks file/layer attribution: %+v", ctx)
	}
	if len(ctx[0].Hunks) != 1 || ctx[0].Hunks[0].Range != [2]int{1, 6} {
		t.Fatalf("context lacks hunk ranges: %+v", ctx[0].Hunks)
	}
	// Noise files (generated dump) carry an empty sketch.
	if len(ctx[1].Hunks) != 0 {
		t.Fatalf("noise file must carry an empty sketch: %+v", ctx[1])
	}
}
