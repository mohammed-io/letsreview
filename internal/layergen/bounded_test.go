package layergen

import (
	"bytes"
	"strings"
	"testing"
)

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
