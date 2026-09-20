package changestack

import (
	"os"
	"path/filepath"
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

func rowTypes(sections []Section) []string {
	var out []string
	for _, s := range sections {
		if s.Type == "collapsed" {
			out = append(out, "collapsed")
			continue
		}
		for _, r := range s.Rows {
			out = append(out, r.Type)
		}
	}
	return out
}

func joinTypes(t *testing.T, sections []Section) string {
	t.Helper()
	return strings.Join(rowTypes(sections), ",")
}

func TestParseDiffSections(t *testing.T) {
	files := parseDiff(twoHunkDiff)
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}
	f := files[0]
	if f.path != "src/a.ts" || f.lang != "ts" || f.status != "modified" {
		t.Fatalf("unexpected file meta: %+v", f)
	}
	// Hunk 1: ctx1 | del+add pair | 8 ctx (ctx3..ctx10) | add new line.
	// Between hunks: gap collapsed (20). Hunk 2: ctx30 | del30 | ctx31 | add31 | ctx32.
	// Unlike the JS prototype (which dropped the first row at each flush
	// boundary), the Go parser keeps every diff line.
	got := joinTypes(t, f.sections)
	want := "ctx,del,add,ctx,ctx,ctx,ctx,ctx,ctx,ctx,ctx,add,collapsed,ctx,del,ctx,add,ctx"
	if got != want {
		t.Fatalf("unexpected row sequence:\n got: %s\nwant: %s", got, want)
	}
	// The only collapsed bar is the inter-hunk gap.
	var collapsed []int
	for _, s := range f.sections {
		if s.Type == "collapsed" {
			collapsed = append(collapsed, s.Count)
		}
	}
	if len(collapsed) != 1 || collapsed[0] != 20 {
		t.Fatalf("unexpected collapsed counts: %v", collapsed)
	}
	if f.added != 3 || f.deleted != 2 {
		t.Fatalf("unexpected counts: added=%d deleted=%d", f.added, f.deleted)
	}
	// Spot-check row payloads: the del/add pair shares section 1.
	del := f.sections[1].Rows[0]
	if del.OldNo != 2 || del.OldCode != "ctx2" {
		t.Fatalf("unexpected del row: %+v", del)
	}
	add := f.sections[1].Rows[1]
	if add.NewNo != 2 || add.NewCode != "ctx2 changed" {
		t.Fatalf("unexpected add row: %+v", add)
	}
}

func TestParseDiffContextRunCollapse(t *testing.T) {
	// 30 context lines inside one hunk: 8 rendered, 8 collapsed, 8 rendered,
	// 6 collapsed.
	var b strings.Builder
	b.WriteString("diff --git a/big.txt b/big.txt\n")
	b.WriteString("--- a/big.txt\n+++ b/big.txt\n")
	b.WriteString("@@ -1,30 +1,30 @@\n")
	for i := 1; i <= 30; i++ {
		b.WriteString(" line\n")
	}
	files := parseDiff(b.String())
	got := joinTypes(t, files[0].sections)
	want := "ctx,ctx,ctx,ctx,ctx,ctx,ctx,ctx,collapsed,ctx,ctx,ctx,ctx,ctx,ctx,ctx,ctx,collapsed,ctx,ctx,ctx,ctx,ctx,ctx,ctx,ctx,collapsed,ctx,ctx,ctx,ctx,ctx,ctx"
	if got != want {
		t.Fatalf("unexpected run collapse:\n got: %s\nwant: %s", got, want)
	}
	// Collapsed bar counts: 8, 8, then the 6-line tail.
	var collapsed []int
	for _, s := range files[0].sections {
		if s.Type == "collapsed" {
			collapsed = append(collapsed, s.Count)
		}
	}
	if len(collapsed) != 3 || collapsed[0] != 8 || collapsed[1] != 8 || collapsed[2] != 6 {
		t.Fatalf("unexpected collapsed counts: %v", collapsed)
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
	if !files[0].binary || len(files[0].sections) != 0 {
		t.Fatalf("binary file should have no sections: %+v", files[0])
	}
	if files[1].status != "no-diff" || len(files[1].sections) != 0 {
		t.Fatalf("expected no-diff status with empty sections, got %+v", files[1])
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
	if layer.Files[0].Sections == nil || len(layer.Files[0].Sections) == 0 {
		t.Fatalf("fallback layer should carry diff sections")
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

	// Layer files served via FullLayer keep their sections.
	full, ok := stack.FullLayer(1)
	if !ok || len(full.Files[0].Sections) == 0 {
		t.Fatalf("FullLayer should include sections")
	}
	// Summarized drops sections but keeps metadata.
	sum := stack.Summarized()
	if len(sum.Layers[0].Files[0].Sections) != 0 {
		t.Fatalf("Summarized should drop sections")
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
