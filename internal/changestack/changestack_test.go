package changestack

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const twoHunkDiff = `diff --git a/src/a.ts b/src/a.ts
index 111111..222222 100644
--- a/src/a.ts
+++ b/src/a.ts
@@ -1,9 +1,10 @@
 ctx1
-ctx2
+ctx2 changed
 ctx3
 ctx4
 ctx5
 ctx6
 ctx7
 ctx8
 ctx9
 ctx10
+new line
@@ -30,4 +31,5 @@
 ctx30
-del30
 ctx31
+add31
 ctx32
`

func TestParseDiffRawCapture(t *testing.T) {
	files := parseDiff(twoHunkDiff)
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}
	f := files[0]
	if f.path != "src/a.ts" || f.lang != "ts" || f.status != "modified" {
		t.Fatalf("unexpected file meta: %+v", f)
	}
	// The file's raw unified-diff section is captured verbatim for the
	// frontend to parse and render.
	if f.rawDiff != twoHunkDiff {
		t.Fatalf("raw section not captured verbatim:\n got: %q\nwant: %q", f.rawDiff, twoHunkDiff)
	}
	if f.added != 3 || f.deleted != 2 {
		t.Fatalf("unexpected counts: added=%d deleted=%d", f.added, f.deleted)
	}
	// Hunk metadata survives: two hunks at the documented ranges.
	if len(f.hunks) != 2 {
		t.Fatalf("expected 2 hunks, got %d", len(f.hunks))
	}
}

func TestParseDiffBinaryAndNoDiff(t *testing.T) {
	raw := "diff --git a/logo.png b/logo.png\n" +
		"index 111..222 100644\n" +
		"Binary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/empty.txt b/empty.txt\n" +
		"index 111..222 100644\n" +
		"--- a/empty.txt\n" +
		"+++ b/empty.txt\n"
	files := parseDiff(raw)
	if len(files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(files))
	}
	if !files[0].binary {
		t.Fatalf("binary flag not detected: %+v", files[0])
	}
	if files[1].status != "no-diff" {
		t.Fatalf("expected no-diff status, got %+v", files[1])
	}
	// Every file section is captured verbatim, binary or not.
	for i, f := range files {
		if f.rawDiff == "" {
			t.Fatalf("file %d raw section not captured", i)
		}
	}
}

func TestParseDiffRenameAndNewFile(t *testing.T) {
	raw := "diff --git a/old.go b/new.go\n" +
		"similarity index 90%\n" +
		"rename from old.go\n" +
		"rename to new.go\n" +
		"--- a/old.go\n" +
		"+++ b/new.go\n" +
		"@@ -1,2 +1,2 @@\n" +
		" a\n" +
		"-b\n" +
		"+B\n" +
		"diff --git a/fresh.go b/fresh.go\n" +
		"new file mode 100644\n" +
		"index 000000..111111\n" +
		"--- /dev/null\n" +
		"+++ b/fresh.go\n" +
		"@@ -0,0 +1,1 @@\n" +
		"+package main\n"
	files := parseDiff(raw)
	if files[0].status != "renamed" || files[0].path != "new.go" {
		t.Fatalf("unexpected rename parse: %+v", files[0])
	}
	if files[1].status != "added" || files[1].added != 1 {
		t.Fatalf("unexpected new file parse: %+v", files[1])
	}
}

func TestParseDiffWhitespaceOnly(t *testing.T) {
	raw := "diff --git a/w.txt b/w.txt\n" +
		"--- a/w.txt\n" +
		"+++ b/w.txt\n" +
		"@@ -1,2 +1,2 @@\n" +
		" keep\n" +
		"-hello   world\n" +
		"+hello world\n"
	files := parseDiff(raw)
	if !files[0].whitespaceOnly {
		t.Fatalf("expected whitespace-only detection, got %+v", files[0])
	}
}

func TestBuildFindingsAnchorToRealLayer(t *testing.T) {
	raw := "diff --git a/src/a.ts b/src/a.ts\n" +
		"--- a/src/a.ts\n" +
		"+++ b/src/a.ts\n" +
		"@@ -1,2 +1,3 @@\n" +
		" keep\n" +
		"-old\n" +
		"+new\n" +
		"+extra\n"
	layers, err := LoadLayersJSONReader(`{
		"layers": [{"id": 2, "title": "Real layer", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 2, "deleted": 1, "summary": "s"}]}]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	findings, err := LoadFindingsJSONReader(`{
		"findings": [
			{"id": "F1", "severity": "major", "file": "src/a.ts", "line": 2, "title": "t", "detail": "d", "status": "Observed", "labels": [], "layerId": 1},
			{"id": "F9", "severity": "critical", "file": "gone.ts", "line": 3, "title": "t", "detail": "d", "status": "Observed", "labels": [], "layerId": 2}
		],
		"security": {"concerns": [], "blast": {"stats": [], "nodes": [], "edges": []}}
	}`)
	if err != nil {
		t.Fatal(err)
	}

	stack := Build(raw, layers, findings, RepoMeta{Repo: "demo", Branch: "main"})

	// F1 claims layer 1 but its file lives in layer 2 — the rollup follows
	// the file so sidebar counts match where the block renders.
	if len(stack.Layers) != 1 || stack.Layers[0].Findings != 1 {
		t.Fatalf("expected file-based rollup on the real layer, got %+v", stack.Layers)
	}
	// F9's file is no longer in the diff — dropped entirely.
	if len(stack.Findings) != 1 || stack.Findings[0].ID != "F1" {
		t.Fatalf("expected stale-file finding dropped, got %+v", stack.Findings)
	}
	if stack.OverviewStats.Severity.Count != 1 || stack.OverviewStats.Severity.Critical != 0 {
		t.Fatalf("expected severity stats from live findings only, got %+v", stack.OverviewStats.Severity)
	}
}

func TestBuildFallbackSingleLayer(t *testing.T) {
	stack := Build(twoHunkDiff, nil, nil, RepoMeta{Repo: "demo", Branch: "main"})
	if len(stack.Layers) != 1 {
		t.Fatalf("expected single fallback layer, got %d", len(stack.Layers))
	}
	layer := stack.Layers[0]
	if layer.Title != "All changes" || len(layer.Files) != 1 {
		t.Fatalf("unexpected fallback layer: %+v", layer)
	}
	if layer.Files[0].Diff == "" {
		t.Fatalf("fallback layer should carry the raw file diff")
	}
	if stack.OverviewStats.Files.Count != 1 || stack.OverviewStats.Files.Added != "+3" {
		t.Fatalf("unexpected overview stats: %+v", stack.OverviewStats.Files)
	}
	if stack.PR.Repo != "demo" || stack.PR.Branch != "main" {
		t.Fatalf("unexpected pr meta: %+v", stack.PR)
	}
}

func testLayersJSON(t *testing.T, body string) *LayersJSON {
	t.Helper()
	layers, err := LoadLayersJSONReader(body)
	if err != nil {
		t.Fatal(err)
	}
	return layers
}

func TestBuildWithLayersJSON(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "Polish context lines",
			"description": "Changed one line.",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "Edits context."}]
		}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "One file changed.", "whyItMatters": "Low risk.", "risk": "Low risk"}}
	}`)

	findingsJSON, err := LoadFindingsJSONReader(`{
		"findings": [
			{"id": "F1", "severity": "major", "file": "src/a.ts", "line": 2, "title": "t", "detail": "d", "status": "Observed", "labels": ["Correctness"], "layerId": 1},
			{"id": "F2", "severity": "trivial", "file": "src/a.ts", "line": 3, "title": "t", "detail": "d", "status": "Observed", "labels": [], "layerId": 1}
		],
		"security": {"concerns": [], "blast": {"stats": [{"label": "Changed", "count": 1}], "nodes": [], "edges": []}},
		"diagrams": [{"layerId": 1, "diagrams": [{"title": "Flow", "participants": ["A", "B"], "messages": [{"from": 0, "to": 1, "label": "send"}]}]}]
	}`)
	if err != nil {
		t.Fatal(err)
	}

	stack := Build(twoHunkDiff, layersJSON, findingsJSON, RepoMeta{Repo: "demo", Branch: "main"})

	if len(stack.Layers) != 1 {
		t.Fatalf("expected 1 layer, got %d", len(stack.Layers))
	}
	layer := stack.Layers[0]
	if layer.ShortTitle != "Polish context lines" {
		t.Fatalf("unexpected short title %q", layer.ShortTitle)
	}
	if layer.Findings != 2 || layer.Trivial != 1 {
		t.Fatalf("unexpected findings rollup: %+v", layer)
	}
	if len(layer.Diagrams) != 1 || len(layer.Diagrams[0].Participants) != 2 || layer.Diagrams[0].Messages[0].Label != "send" {
		t.Fatalf("unexpected diagrams: %+v", layer.Diagrams)
	}
	if got := layer.Files[0].Summary; got != "Edits context." {
		t.Fatalf("expected file summary from JSON, got %q", got)
	}
	if len(stack.BlastNodes) == 0 || stack.BlastNodes[0].Kind != "layer" {
		t.Fatalf("expected synthesized blast layer node, got %+v", stack.BlastNodes)
	}
	if stack.BlastStats[0].Label == "Changed" && stack.BlastStats[0].Count != 1 {
		t.Fatalf("unexpected blast stats: %+v", stack.BlastStats)
	}
	// All findings (any severity) ride on the stack for inline diff rendering,
	// sorted by file then line.
	if len(stack.Findings) != 2 || stack.Findings[0].ID != "F1" || stack.Findings[1].ID != "F2" {
		t.Fatalf("expected all findings on stack, got %+v", stack.Findings)
	}
	// Chip order matches the prototype: severity chips first, risk last.
	if stack.Summary.Chips[0].Label != "1 Trivial" || stack.Summary.Chips[1].Label != "Low risk" {
		t.Fatalf("unexpected chips: %+v", stack.Summary.Chips)
	}

	// Layer files served via FullLayer keep their raw diff.
	full, ok := stack.FullLayer(1)
	if !ok || full.Files[0].Diff == "" {
		t.Fatalf("FullLayer should include the raw diff")
	}
	// Summarized drops the diff but keeps metadata.
	sum := stack.Summarized()
	if sum.Layers[0].Files[0].Diff != "" {
		t.Fatalf("Summarized should drop the diff")
	}
}

func TestBuildUncoveredFilesLandInAdditionalLayer(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "Covered work",
			"description": "Covers one file.",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 3, "deleted": 2, "summary": ""}]
		}],
		"overview": {"totals": {"files": 1, "added": 3, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	raw := twoHunkDiff + "diff --git a/extra.go b/extra.go\nnew file mode 100644\n--- /dev/null\n+++ b/extra.go\n@@ -0,0 +1,1 @@\n+package extra\n"
	stack := Build(raw, layersJSON, nil, RepoMeta{Repo: "demo"})
	if len(stack.Layers) != 2 {
		t.Fatalf("expected 2 layers, got %d", len(stack.Layers))
	}
	last := stack.Layers[len(stack.Layers)-1]
	if last.Title != "Additional changes" || last.ID != 2 || len(last.Files) != 1 || last.Files[0].Path != "extra.go" {
		t.Fatalf("unexpected additional layer: %+v", last)
	}
	first := stack.Layers[0]
	if first.Title != "Covered work" || len(first.Files) != 1 {
		t.Fatalf("unexpected first layer: %+v", first)
	}
}

func TestLoadLayersJSONFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "layers.json")
	body := `{"layers":[{"id":2,"title":"T","description":"D","files":[]}],"overview":{"totals":{"files":0,"added":0,"removed":0},"summary":{"whatChanged":"w","whyItMatters":"m","risk":"Low risk"}}}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	layers, err := LoadLayersJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(layers.Layers) != 1 || layers.Layers[0].ID != 2 {
		t.Fatalf("unexpected layers: %+v", layers.Layers)
	}
	if _, err := LoadLayersJSON(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestLoadFindingsJSONOptional(t *testing.T) {
	findings, err := LoadFindingsJSON(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("missing findings file should be allowed: %v", err)
	}
	if len(findings.Findings) != 0 {
		t.Fatalf("expected empty findings, got %+v", findings.Findings)
	}
}

func TestLoadSecurityAndReviewPassArtifacts(t *testing.T) {
	security, err := LoadSecurityJSONReader(`{
		"security": {"concerns": [{"id": "F1", "title": "t", "detail": "d", "severity": "High", "status": "Observed", "files": ["src/a.ts"], "layerId": 1, "evidence": ["F1"]}],
			"blast": {"stats": [{"label": "Changed", "count": 1}], "nodes": [], "edges": []}},
		"diagrams": [{"layerId": 1, "diagrams": [{"title": "Flow", "participants": ["A", "B"], "messages": [{"from": 0, "to": 1, "label": "send"}]}]}]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(security.Security.Concerns) != 1 || len(security.Diagrams) != 1 {
		t.Fatalf("unexpected security output: %+v", security)
	}

	review, err := LoadReviewJSONReader(`{
		"findings": [{"id": "F1", "severity": "major", "file": "src/a.ts", "line": 2, "title": "t", "detail": "d", "status": "Observed", "labels": [], "layerId": 1}]
	}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(review.Findings) != 1 {
		t.Fatalf("unexpected review output: %+v", review)
	}

	merged := MergeFindings(security, review)
	if len(merged.Findings) != 1 || len(merged.Security.Concerns) != 1 || len(merged.Diagrams) != 1 {
		t.Fatalf("merged findings lost a pass section: %+v", merged)
	}
	if merged.Security.Blast.Stats == nil || merged.Security.Blast.Nodes == nil || merged.Security.Blast.Edges == nil {
		t.Fatalf("merged blast sections should be non-nil: %+v", merged.Security.Blast)
	}

	empty := MergeFindings(nil, nil)
	if empty.Findings == nil || empty.Diagrams == nil {
		t.Fatalf("nil merge should yield empty sections: %+v", empty)
	}
	if _, err := LoadSecurityJSONReader("not json"); err == nil {
		t.Fatal("expected error for malformed security JSON")
	}
	if _, err := LoadReviewJSONReader("not json"); err == nil {
		t.Fatal("expected error for malformed review JSON")
	}
}

func TestShortTitle(t *testing.T) {
	if got := shortTitle("short"); got != "short" {
		t.Fatalf("got %q", got)
	}
	long := "a very long layer title that exceeds thirty chars"
	if got := shortTitle(long); got != "a very long layer title that…" {
		t.Fatalf("got %q", got)
	}
	// Rune-safe: multibyte titles must not be sliced mid-rune.
	unicode := "Schicht für unterbrechungsfreie Medienaufzeichnung"
	if got := shortTitle(unicode); !strings.HasSuffix(got, "…") {
		t.Fatalf("got %q", got)
	}
}

func TestRevisionChangesWithInput(t *testing.T) {
	a := Revision(twoHunkDiff, "", "")
	b := Revision(twoHunkDiff+"x", "", "")
	if a == b {
		t.Fatal("revision should change with diff content")
	}
	if len(a) != 64 {
		t.Fatalf("expected sha256 hex, got %q", a)
	}
}

func TestFormatCount(t *testing.T) {
	cases := map[int]string{0: "0", 42: "42", 6822: "6,822", 1234567: "1,234,567"}
	for in, want := range cases {
		if got := formatCount(in); got != want {
			t.Fatalf("formatCount(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestBlastEnrichmentFillsLayerAndFileLinks(t *testing.T) {
	raw := "diff --git a/src/a.ts b/src/a.ts\n" +
		"--- a/src/a.ts\n" +
		"+++ b/src/a.ts\n" +
		"@@ -1,2 +1,3 @@\n" +
		" keep\n" +
		"-old\n" +
		"+new\n" +
		"+extra\n"
	layers := testLayersJSON(t, `{
		"layers": [{
			"id": 2, "title": "Real layer", "description": "Why this matters.",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 2, "deleted": 1, "summary": "s"}]
		}],
		"overview": {"totals": {"files": 1, "added": 2, "removed": 1}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)
	findings, err := LoadFindingsJSONReader(`{
		"findings": [],
		"security": {"concerns": [], "blast": {
			"stats": [],
			"nodes": [
				{"id": "n2", "kind": "layer", "title": "Real layer", "sub": "api", "lines": 3, "tags": [], "dependents": 1, "security": [], "impact": "", "stack": 0},
				{"id": "f-a", "kind": "file", "title": "a.ts", "sub": "(fn)", "lines": 3, "impact": "upstream"}
			],
			"edges": [{"from": "f-a", "to": "n2", "kind": "", "label": "uses"}]
		}}
	}`)
	if err != nil {
		t.Fatal(err)
	}
	stack := Build(raw, layers, findings, RepoMeta{Repo: "demo", Branch: "main"})
	if len(stack.BlastNodes) != 2 {
		t.Fatalf("expected 2 blast nodes, got %+v", stack.BlastNodes)
	}
	var layerNode, fileNode *BlastNode
	for i := range stack.BlastNodes {
		switch stack.BlastNodes[i].ID {
		case "n2":
			layerNode = &stack.BlastNodes[i]
		case "f-a":
			fileNode = &stack.BlastNodes[i]
		}
	}
	if layerNode == nil || fileNode == nil {
		t.Fatalf("missing expected nodes: %+v", stack.BlastNodes)
	}
	if layerNode.LayerID != 2 || layerNode.Why != "Why this matters." {
		t.Fatalf("layer node not enriched: %+v", layerNode)
	}
	if layerNode.Impact != "changed" || layerNode.Stack != 1 {
		t.Fatalf("layer defaults missing: %+v", layerNode)
	}
	if fileNode.FilePath != "src/a.ts" || fileNode.LayerID != 2 {
		t.Fatalf("file node path not resolved: %+v", fileNode)
	}
	if len(stack.BlastEdges) != 1 || stack.BlastEdges[0].Kind != "changed" {
		t.Fatalf("edge kind should default to changed: %+v", stack.BlastEdges)
	}
}

func TestResolveBlastFilePathAmbiguous(t *testing.T) {
	paths := []string{"a/x.ts", "b/x.ts"}
	if got := resolveBlastFilePath("x.ts", paths); got != "" {
		t.Fatalf("ambiguous basename should stay unresolved, got %q", got)
	}
	if got := resolveBlastFilePath("a/x.ts", paths); got != "a/x.ts" {
		t.Fatalf("exact path should resolve, got %q", got)
	}
}

func TestBuildDerivesHunkRanges(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "Edit a.ts",
			"description": "Changed a.ts.",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]
		}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	stack := Build(twoHunkDiff, layersJSON, nil, RepoMeta{Repo: "demo", Branch: "main"})
	got := stack.Layers[0].Files[0].Hunks
	want := []HunkRange{{NewStart: 1, NewEnd: 10}, {NewStart: 31, NewEnd: 35}}
	if len(got) != len(want) {
		t.Fatalf("expected hunks %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hunk %d: expected %v, got %v", i, want[i], got[i])
		}
	}
	// Hunks are metadata: they survive Summarized like added/deleted do.
	if len(stack.Summarized().Layers[0].Files[0].Hunks) != 2 {
		t.Fatalf("Summarized should keep hunk metadata")
	}
}

func TestBuildHunksForBinaryAndDeletionOnly(t *testing.T) {
	raw := "diff --git a/logo.png b/logo.png\n" +
		"Binary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/gone.txt b/gone.txt\n" +
		"index 111111..222222 100644\n" +
		"--- a/gone.txt\n" +
		"+++ b/gone.txt\n" +
		"@@ -5,2 +5,0 @@\n" +
		"-deleted one\n" +
		"-deleted two\n"
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "Everything",
			"description": "d",
			"files": [
				{"path": "logo.png", "status": "modified", "added": 0, "deleted": 0, "summary": "s"},
				{"path": "gone.txt", "status": "modified", "added": 0, "deleted": 2, "summary": "s"}
			]
		}],
		"overview": {"totals": {"files": 2, "added": 0, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	stack := Build(raw, layersJSON, nil, RepoMeta{Repo: "demo", Branch: "main"})
	files := stack.Layers[0].Files
	if files[0].Hunks != nil {
		t.Fatalf("binary file should have no hunks, got %v", files[0].Hunks)
	}
	// A deletion-only hunk (newCount 0) collapses to the insertion point.
	want := HunkRange{NewStart: 5, NewEnd: 5}
	if len(files[1].Hunks) != 1 || files[1].Hunks[0] != want {
		t.Fatalf("expected deletion-only hunk %v, got %v", want, files[1].Hunks)
	}
}

func TestBuildMergesUncoveredIntoModelAdditional(t *testing.T) {
	// The model emitted its own "Additional changes" layer (the prompt
	// requires one) but failed to cover extra.ts — Build must merge the
	// uncovered file into the existing layer, not create a duplicate.
	layersJSON := testLayersJSON(t, `{
		"layers": [
			{"id": 1, "title": "Real feature", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]},
			{"id": 2, "title": "Additional changes", "description": "Housekeeping.", "files": []}
		],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	raw := twoHunkDiff + "diff --git a/extra.ts b/extra.ts\nindex 333333..444444 100644\n--- a/extra.ts\n+++ b/extra.ts\n@@ -0,0 +1,1 @@\n+export const x = 1\n"
	stack := Build(raw, layersJSON, nil, RepoMeta{Repo: "demo", Branch: "main"})

	titled := 0
	idx := -1
	for i, l := range stack.Layers {
		if l.Title == "Additional changes" {
			titled++
			idx = i
		}
	}
	if titled != 1 {
		t.Fatalf("expected exactly 1 'Additional changes' layer, got %d (layers: %v)", titled, stack.Layers)
	}
	var paths []string
	for _, f := range stack.Layers[idx].Files {
		paths = append(paths, f.Path)
	}
	if len(paths) != 1 || paths[0] != "extra.ts" {
		t.Fatalf("expected uncovered extra.ts merged in, got %v", paths)
	}
}

func TestBuildGitIgnoredAlertLayer(t *testing.T) {
	raw := twoHunkDiff +
		"diff --git a/.playwright-mcp/page-1.yml b/.playwright-mcp/page-1.yml\nindex 333333..444444 100644\n--- a/.playwright-mcp/page-1.yml\n+++ b/.playwright-mcp/page-1.yml\n@@ -0,0 +1,1 @@\n+snapshot\n" +
		"diff --git a/debug.log b/debug.log\nindex 555555..666666 100644\n--- a/debug.log\n+++ b/debug.log\n@@ -0,0 +1,1 @@\n+noise\n"
	layersJSON := testLayersJSON(t, `{
		"layers": [
			{"id": 1, "title": "Real feature", "description": "d", "files": [
				{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"},
				{"path": ".playwright-mcp/page-1.yml", "status": "added", "added": 1, "deleted": 0, "summary": "s"}
			]},
			{"id": 2, "title": "Housekeeping", "description": "d", "files": [{"path": "debug.log", "status": "added", "added": 1, "deleted": 0, "summary": "s"}]}
		],
		"overview": {"totals": {"files": 3, "added": 6, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	// .env-like exact match comes from the repo's check-ignore; here a
	// tracked file that matches an ignore rule is simulated via meta.
	meta := RepoMeta{Repo: "demo", Branch: "main", Ignored: map[string]bool{"debug.log": true}}
	stack := Build(raw, layersJSON, nil, meta)

	var alert *Layer
	var real *Layer
	for i := range stack.Layers {
		switch stack.Layers[i].Title {
		case "Should be git ignored":
			alert = &stack.Layers[i]
		case "Real feature":
			real = &stack.Layers[i]
		}
	}
	if alert == nil {
		t.Fatalf("expected alert layer, got %+v", stack.Layers)
	}
	if real == nil || len(real.Files) != 1 || real.Files[0].Path != "src/a.ts" {
		t.Fatalf("real layer should keep only src/a.ts, got %+v", real)
	}
	if len(alert.Files) != 2 {
		t.Fatalf("expected 2 alert files, got %+v", alert.Files)
	}
	byPath := map[string]File{}
	for _, f := range alert.Files {
		byPath[f.Path] = f
	}
	p := byPath[".playwright-mcp/page-1.yml"]
	if !p.MaybeIgnored {
		t.Fatalf("snapshot file should be a heuristic match: %+v", p)
	}
	d := byPath["debug.log"]
	if d.MaybeIgnored {
		t.Fatalf("exact gitignore match must not be flagged maybe: %+v", d)
	}
	// Real source stays out of the alert layer.
	if _, ok := byPath["src/a.ts"]; ok {
		t.Fatal("src/a.ts must not be in the alert layer")
	}
}

func TestBuildNoAlertLayerWithoutIgnorableFiles(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{"id": 1, "title": "Real feature", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)
	stack := Build(twoHunkDiff, layersJSON, nil, RepoMeta{Repo: "demo", Branch: "main"})
	for _, l := range stack.Layers {
		if l.Title == "Should be git ignored" {
			t.Fatal("alert layer must not exist when nothing looks ignorable")
		}
	}
}

func TestLoadLayersJSONGitIgnoredOptional(t *testing.T) {
	with := testLayersJSON(t, `{
		"layers": [{"id": 1, "title": "T", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]}],
		"gitignored": [{"path": "src/a.ts", "reason": "generated bundle committed by mistake"}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)
	if len(with.GitIgnored) != 1 || with.GitIgnored[0].Path != "src/a.ts" || with.GitIgnored[0].Reason == "" {
		t.Fatalf("expected parsed gitignored entry, got %+v", with.GitIgnored)
	}
	without := testLayersJSON(t, `{
		"layers": [{"id": 1, "title": "T", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)
	if len(without.GitIgnored) != 0 {
		t.Fatalf("absent gitignored must parse as empty, got %+v", without.GitIgnored)
	}
}

func TestBuildAiFlaggedGitIgnored(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{"id": 1, "title": "Real feature", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]}],
		"gitignored": [
			{"path": "src/a.ts", "reason": "looks like a committed build bundle"},
			{"path": "ghost/out.js", "reason": "phantom path, present in no layer"}
		],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)
	stack := Build(twoHunkDiff, layersJSON, nil, RepoMeta{Repo: "demo", Branch: "main"})

	var alert *Layer
	for i := range stack.Layers {
		switch stack.Layers[i].Title {
		case "Should be git ignored":
			alert = &stack.Layers[i]
		case "Real feature":
			if len(stack.Layers[i].Files) != 0 {
				t.Fatalf("AI-flagged file must leave its layer, got %+v", stack.Layers[i].Files)
			}
		}
	}
	if alert == nil {
		t.Fatal("expected alert layer from AI flag alone")
	}
	if len(alert.Files) != 1 || alert.Files[0].Path != "src/a.ts" {
		t.Fatalf("expected only src/a.ts in alert, got %+v", alert.Files)
	}
	if !alert.Files[0].MaybeIgnored {
		t.Fatal("AI-only flag is a suggestion, not an exact match: MaybeIgnored must be true")
	}
}

// QALAMIO-74: the host owns the "Additional changes" section. Whatever the
// layering data contains — a catch-all, none, several case/space variants,
// empty or populated — Build assembles at most one host-titled catch-all,
// dead last below the git-ignored alert, holding every catch-all file plus
// everything uncovered (deduplicated by path), and drops the section when
// it holds no files.
func TestBuildNormalizesAdditionalChanges(t *testing.T) {
	yFile := "diff --git a/y.ts b/y.ts\nnew file mode 100644\n--- /dev/null\n+++ b/y.ts\n@@ -0,0 +1,1 @@\n+const y = 1\n"
	extraFile := "diff --git a/extra.ts b/extra.ts\nnew file mode 100644\n--- /dev/null\n+++ b/extra.ts\n@@ -0,0 +1,1 @@\n+export const x = 1\n"

	layersJSONWith := func(t *testing.T, catchAlls ...string) *LayersJSON {
		t.Helper()
		layers := `{"id": 1, "title": "Real feature", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]}`
		for i, ca := range catchAlls {
			files := `[{"path": "x.ts", "status": "added", "added": 1, "deleted": 0, "summary": "s"}]`
			if i == 1 {
				files = `[{"path": "x.ts", "status": "added", "added": 1, "deleted": 0, "summary": "s"},{"path": "y.ts", "status": "added", "added": 1, "deleted": 0, "summary": "s"}]`
			}
			layers += fmt.Sprintf(`,{"id": %d, "title": %q, "description": "Catch-all.", "files": %s}`, i+2, ca, files)
		}
		return testLayersJSON(t, fmt.Sprintf(`{"layers": [%s], "overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}}`, layers))
	}

	xDiff := "diff --git a/x.ts b/x.ts\nnew file mode 100644\n--- /dev/null\n+++ b/x.ts\n@@ -0,0 +1,1 @@\n+const x = 1\n"

	t.Run("variant catch-all plus uncovered merges into one host layer, last", func(t *testing.T) {
		raw := twoHunkDiff + xDiff + extraFile
		stack := Build(raw, layersJSONWith(t, "  additional CHANGES "), nil, RepoMeta{Repo: "demo"})
		if len(stack.Layers) != 2 {
			t.Fatalf("expected 2 layers, got %d (%v)", len(stack.Layers), stack.Layers)
		}
		last := stack.Layers[1]
		if last.Title != "Additional changes" || last.ShortTitle != "Additional changes" {
			t.Fatalf("catch-all must be host-titled: %+v", last)
		}
		var paths []string
		for _, f := range last.Files {
			paths = append(paths, f.Path)
		}
		want := []string{"x.ts", "extra.ts"} // model-routed file, then uncovered sweep
		if !slices.Equal(paths, want) {
			t.Fatalf("merged catch-all files = %v, want %v", paths, want)
		}
	})

	t.Run("missing catch-all is created from uncovered files", func(t *testing.T) {
		raw := twoHunkDiff + extraFile
		stack := Build(raw, layersJSONWith(t), nil, RepoMeta{Repo: "demo"})
		if len(stack.Layers) != 2 || stack.Layers[1].Title != "Additional changes" {
			t.Fatalf("uncovered file must surface in a host-created catch-all: %+v", stack.Layers)
		}
		if len(stack.Layers[1].Files) != 1 || stack.Layers[1].Files[0].Path != "extra.ts" {
			t.Fatalf("created catch-all must hold the uncovered file: %+v", stack.Layers[1].Files)
		}
	})

	t.Run("empty catch-all shows no section", func(t *testing.T) {
		stack := Build(twoHunkDiff, layersJSONWith(t, "Additional changes"), nil, RepoMeta{Repo: "demo"})
		if len(stack.Layers) != 1 || stack.Layers[0].Title != "Real feature" {
			t.Fatalf("fully categorized diff must show no hollow bucket: %+v", stack.Layers)
		}
	})

	t.Run("multiple variants merge deduplicated", func(t *testing.T) {
		raw := twoHunkDiff + xDiff + yFile
		stack := Build(raw, layersJSONWith(t, "Additional changes", "  additional CHANGES "), nil, RepoMeta{Repo: "demo"})
		if len(stack.Layers) != 2 {
			t.Fatalf("variants must collapse into one layer, got %d (%v)", len(stack.Layers), stack.Layers)
		}
		last := stack.Layers[1]
		if last.Title != "Additional changes" {
			t.Fatalf("merged layer must carry the host title: %+v", last)
		}
		var paths []string
		for _, f := range last.Files {
			paths = append(paths, f.Path)
		}
		want := []string{"x.ts", "y.ts"}
		if !slices.Equal(paths, want) {
			t.Fatalf("merged files = %v, want %v (deduplicated)", paths, want)
		}
	})

	t.Run("git-ignored alert stays above the catch-all", func(t *testing.T) {
		raw := twoHunkDiff + xDiff +
			"diff --git a/debug.log b/debug.log\nnew file mode 100644\n--- /dev/null\n+++ b/debug.log\n@@ -0,0 +1,1 @@\n+noise\n"
		layersJSON := testLayersJSON(t, `{
			"layers": [
				{"id": 1, "title": "Real feature", "description": "d", "files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s"}]},
				{"id": 2, "title": "additional changes", "description": "Catch-all.", "files": [{"path": "x.ts", "status": "added", "added": 1, "deleted": 0, "summary": "s"}]}
			],
			"overview": {"totals": {"files": 2, "added": 5, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
		}`)
		stack := Build(raw, layersJSON, nil, RepoMeta{Repo: "demo", Ignored: map[string]bool{"debug.log": true}})
		var titles []string
		for _, l := range stack.Layers {
			titles = append(titles, l.Title)
		}
		want := []string{"Real feature", "Should be git ignored", "Additional changes"}
		if !slices.Equal(titles, want) {
			t.Fatalf("layer order = %v, want %v", titles, want)
		}
	})
}

func TestBuildOrdersCatchAllLayersLast(t *testing.T) {
	// The model puts its catch-all first and a generated file (gitignored)
	// inside it: Build must still end with gitignored above additional.
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "Additional changes",
			"description": "Catch-all.",
			"files": [
				{"path": "src/a.ts", "status": "modified", "added": 3, "deleted": 2, "summary": ""},
				{"path": "gen/bundle.js", "status": "added", "added": 9, "deleted": 0, "summary": ""}
			]
		}, {
			"id": 2,
			"title": "Real work",
			"description": "Covers nothing new.",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 3, "deleted": 2, "summary": ""}]
		}],
		"overview": {"totals": {"files": 2, "added": 12, "removed": 2}, "summary": {"whatChanged": "w", "whyItMatters": "m", "risk": "Low risk"}}
	}`)

	raw := twoHunkDiff + "diff --git a/gen/bundle.js b/gen/bundle.js\nnew file mode 100644\n--- /dev/null\n+++ b/gen/bundle.js\n@@ -0,0 +1,9 @@\n+bundle\n"
	stack := Build(raw, layersJSON, nil, RepoMeta{Repo: "demo", Ignored: map[string]bool{"gen/bundle.js": true}})
	if len(stack.Layers) != 3 {
		t.Fatalf("expected 3 layers, got %d", len(stack.Layers))
	}
	titles := []string{stack.Layers[0].Title, stack.Layers[1].Title, stack.Layers[2].Title}
	if titles[0] != "Real work" || titles[1] != "Should be git ignored" || titles[2] != "Additional changes" {
		t.Fatalf("unexpected order: %v", titles)
	}
}

func TestSummarizeWhatChanged(t *testing.T) {
	mk := func(title string, n int) Layer {
		l := Layer{Title: title}
		for i := 0; i < n; i++ {
			l.Files = append(l.Files, File{Path: "f.go"})
		}
		return l
	}
	got := summarizeWhatChanged([]Layer{
		mk("Should be git ignored", 100),
		mk("Video Finalization and Export", 8),
		mk("Additional changes", 62),
		mk("Captions and Transcription Services", 6),
	}, 359)
	want := "The change touches video finalization and export and captions and transcription services across 359 files in 4 layers."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := summarizeWhatChanged([]Layer{mk("All changes", 3)}, 3); got != "Working tree changes across 3 files." {
		t.Fatalf("catch-all-only fallback wrong: %q", got)
	}
}

func TestSummarizeWhyItMatters(t *testing.T) {
	findings := []Finding{
		{ID: "R1", Severity: "major", File: "b.ts", Line: 3, Title: "Dropped write loses the update"},
		{ID: "R2", Severity: "critical", File: "a.ts", Line: 1, Title: "Bearer links lose expiry on rotation"},
		{ID: "R3", Severity: "minor", File: "c.ts", Line: 9, Title: "Typo"},
	}
	concerns := []ConcernIn{
		{ID: "S1", Severity: "High", Title: "Presigned URLs in committed logs"},
		{ID: "S2", Severity: "Low", Title: "Weak cipher"},
	}
	got := summarizeWhyItMatters(findings, concerns)
	want := "Review flagged 1 critical, 1 major findings: Bearer links lose expiry on rotation; Dropped write loses the update; plus 1 security concern: Presigned URLs in committed logs."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := summarizeWhyItMatters(nil, nil); got != "The security and review passes have not reported yet — impact assessment lands with their findings." {
		t.Fatalf("empty state wrong: %q", got)
	}
	minor := []Finding{{ID: "R9", Severity: "minor", File: "x.ts", Title: "Nit"}}
	if got := summarizeWhyItMatters(minor, nil); got != "No critical or major findings; 1 minor notes worth a look." {
		t.Fatalf("minor-only wrong: %q", got)
	}
}

func TestBuildPrefersModelSummaryAndDefaultsRisk(t *testing.T) {
	layersJSON := testLayersJSON(t, `{
		"layers": [{
			"id": 1,
			"title": "L",
			"description": "d",
			"files": [{"path": "src/a.ts", "status": "modified", "added": 4, "deleted": 2, "summary": "s",
				"hunkSummaries": [{"start": 2, "end": 3, "severity": "high", "text": "Adds y."}]}]
		}],
		"overview": {"totals": {"files": 1, "added": 4, "removed": 2}, "summary": {"whatChanged": "Adds y and z.", "whyItMatters": "", "risk": ""}}
	}`)
	stack := Build(twoHunkDiff, layersJSON, &FindingsJSON{}, RepoMeta{Repo: "demo", Branch: "main"})
	// The model's domain-language summary wins over the title enumeration,
	// closed with the review scope so counts are never lost.
	if stack.Summary.WhatChanged != "Adds y and z. Across 1 file in 1 layer." {
		t.Fatalf("unexpected whatChanged: %q", stack.Summary.WhatChanged)
	}
	// An empty artifact risk must default, never render an empty chip.
	for _, c := range stack.Summary.Chips {
		if strings.TrimSpace(c.Label) == "" {
			t.Fatalf("empty chip rendered: %+v", stack.Summary.Chips)
		}
	}
	// Hunk summaries ride the file into the view model.
	got := stack.Layers[0].Files[0].HunkSummaries
	if len(got) != 1 || got[0].Start != 2 || got[0].End != 3 || got[0].Severity != "high" || got[0].Text != "Adds y." {
		t.Fatalf("hunk summaries missing from file: %+v", got)
	}
}

func TestSummarizeWhyItMattersConcernsWithoutFindings(t *testing.T) {
	concerns := []ConcernIn{
		{ID: "S1", Severity: "High", Title: "Presigned URLs in logs"},
		{ID: "S2", Severity: "Critical", Title: "Bearer token in snapshot"},
	}
	got := summarizeWhyItMatters(nil, concerns)
	want := "No critical or major review findings; plus 2 security concerns: Presigned URLs in logs; Bearer token in snapshot."
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
