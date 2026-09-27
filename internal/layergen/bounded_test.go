package layergen

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestStagedArtifactHeavyDiffKeepsSourceSketchAndReportsPartialCoverage(t *testing.T) {
	artifact := "diff --git a/.playwright-mcp/console.log b/.playwright-mcp/console.log\nnew file mode 100644\n--- /dev/null\n+++ b/.playwright-mcp/console.log\n@@ -0,0 +1,14000 @@\n" + strings.Repeat("+"+strings.Repeat("x", 40)+"\n", 14000)
	p := NewPipeline(Options{})
	st, rc, manifest, err := p.stageInputsFromRaw(artifact + fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	if !rc.Truncated || len(rc.Omitted) != 1 || rc.Omitted[0].FileID != "file-1" {
		t.Fatalf("artifact omission must be explicit: truncated=%v omitted=%+v", rc.Truncated, rc.Omitted)
	}
	if rc.Files[1].ContentCoverage != "full" || !strings.Contains(evidenceTable(rc.Files), "content=partial") {
		t.Fatal("analysis prompt does not disclose partial coverage")
	}
	if len(manifest.Files) != 3 || manifest.Files[1].ID != "file-2" || manifest.Files[1].Path != "cmd/app.go" {
		t.Fatalf("file identity shifted when content was bounded: %+v", manifest.Files)
	}
	hydrated, err := HydrateLayersJSON(manifest, GroupingOutput{Layers: []GroupingLayer{{Title: "Changes", Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}, {ID: "file-3"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID    string            `json:"id"`
		Hunks []json.RawMessage `json:"hunks"`
	}
	if err := json.Unmarshal(mustDescribeJSON(t, st.DiffText, manifest, hydrated), &entries); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.ID == "file-2" && len(e.Hunks) > 0 {
			return
		}
	}
	t.Fatal("describe still receives no source sketch behind artifacts")
}

func section(want string, bodyLines int) []byte {
	var b bytes.Buffer
	b.WriteString("diff --git a/" + want + " b/" + want + "\n")
	b.WriteString("--- a/" + want + "\n+++ b/" + want + "\n")
	for i := 0; i < bodyLines; i++ {
		b.WriteString("+" + strings.Repeat("x", 40) + "\n")
	}
	return b.Bytes()
}

func TestBoundDiffUnderBudgetUnchanged(t *testing.T) {
	raw := section("a.go", 5)
	got := boundDiff(raw, 10<<20, 64<<10)
	if !bytes.Equal(got, raw) {
		t.Fatal("expected input unchanged under budget")
	}
}

func TestBoundDiffSourceSurvivesEarlierArtifacts(t *testing.T) {
	for _, path := range []string{".playwright-mcp/page.yml", "package-lock.json", "dist/bundle.js"} {
		t.Run(path, func(t *testing.T) {
			artifact := section(path, 4000)
			source := section("src/auth.ts", 5)
			raw := append(append([]byte{}, artifact...), source...)
			got := boundDiff(raw, 8<<10, 8<<10)
			if !bytes.Contains(got, source) {
				t.Fatal("source change lost behind artifact content")
			}
			if !bytes.Contains(got, []byte("[letsreview] context budget: "+path)) {
				t.Fatal("artifact truncation must be explicit")
			}
		})
	}
}

func TestBoundDiffCapsLargeFileEvenWhenItFitsRemainingBudget(t *testing.T) {
	raw := append(section("large.go", 1500), section("later.go", 1500)...)
	got := boundDiff(raw, 70<<10, 32<<10)
	if !bytes.Contains(got, []byte("+++ b/later.go\n")) ||
		!bytes.Contains(got, []byte("[letsreview] context budget: large.go truncated")) {
		t.Fatal("large first file monopolized the source budget")
	}
}

func TestBoundDiffTruncatesOversizedFileSection(t *testing.T) {
	big := section("big.go", 4000) // ~176KB, over the 64KB file budget
	small := section("small.go", 5)
	raw := append(append([]byte{}, big...), small...)

	// Total budget fits neither file whole but leaves room for the second.
	got := boundDiff(raw, 100<<10, 64<<10)

	if !bytes.Contains(got, []byte("+++ b/big.go\n")) {
		t.Fatal("expected big.go section header to survive")
	}
	if !bytes.Contains(got, []byte("[letsreview] context budget: big.go truncated — first ")) {
		t.Fatal("expected a truncation marker for big.go")
	}
	if !bytes.Contains(got, []byte("+++ b/small.go\n")) {
		t.Fatal("expected small.go section intact after truncation")
	}
	if bytes.Count(got, []byte("diff --git ")) != 2 {
		t.Fatalf("expected both sections present, got %d headers", bytes.Count(got, []byte("diff --git ")))
	}
	if len(got) >= len(raw) {
		t.Fatalf("expected output smaller than input: %d vs %d", len(got), len(raw))
	}
}

func TestBoundDiffOmitsWhenBudgetExhausted(t *testing.T) {
	first := section("first.go", 3000) // ~132KB
	second := section("second.go", 10)
	raw := append(append([]byte{}, first...), second...)

	// The total barely clears the per-file cap: first.go truncates to the
	// cap and leaves under minKeptBytes for the second — omitted whole.
	got := boundDiff(raw, 64<<10+200, 64<<10)

	if !bytes.Contains(got, []byte("+++ b/first.go\n")) {
		t.Fatal("expected first.go intact")
	}
	if bytes.Contains(got, []byte("+++ b/second.go\n")) {
		t.Fatal("expected second.go omitted")
	}
	if !bytes.Contains(got, []byte("[letsreview] context budget: second.go omitted (")) {
		t.Fatal("expected an omission marker for second.go")
	}
}

func TestBoundDiffTruncatesAtLineBoundary(t *testing.T) {
	big := section("big.go", 4000)
	got := boundDiff(big, 8<<10, 64<<10)
	if !bytes.Contains(got, []byte("[letsreview] context budget: big.go truncated")) {
		t.Fatal("expected truncation marker")
	}
	// The cut must land on a newline: every non-marker line ends with \n.
	lines := bytes.Split(got, []byte("\n"))
	for i, l := range lines {
		if i == len(lines)-1 {
			continue // trailing element after final \n
		}
		if len(l) == 0 {
			continue
		}
		if !bytes.HasPrefix(l, []byte("+")) && !bytes.HasPrefix(l, []byte("diff --git")) &&
			!bytes.HasPrefix(l, []byte("---")) && !bytes.HasPrefix(l, []byte("+++")) &&
			!bytes.Contains(l, []byte("[letsreview]")) {
			t.Fatalf("line %d is not a complete diff line: %q", i, l)
		}
	}
}

func TestBoundDiffSectionPathFallsBackForRenames(t *testing.T) {
	sec := []byte("diff --git a/old.go b/new.go\nrename from old.go\nrename to new.go\n")
	if got := sectionPath(sec); got != "new.go" {
		t.Fatalf("expected new.go, got %q", got)
	}
	if got := sectionPath([]byte("not a diff")); got != "(unknown path)" {
		t.Fatalf("expected unknown-path fallback, got %q", got)
	}
}
