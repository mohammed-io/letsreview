package layergen

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// diffSection builds one valid unified-diff section: an n-line hunk that
// replaces four context lines, half deletions and half additions.
func diffSection(path string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n", path, path, path, path)
	fmt.Fprintf(&b, "@@ -1,%d +1,%d @@\n", n/2, n/2)
	for range n / 2 {
		b.WriteString("-" + strings.Repeat("x", 40) + "\n")
	}
	for range n / 2 {
		b.WriteString("+" + strings.Repeat("x", 40) + "\n")
	}
	return b.String()
}

// mustDescribeJSON renders the describe context and hides the coverage
// returns for tests that only consume the payload.
func mustDescribeJSON(t *testing.T, bounded string, m DiffManifest, hydrated *changestack.LayersJSON) []byte {
	t.Helper()
	raw, _, _ := describeContextJSON(bounded, m, hydrated)
	return raw
}

// TestCoverageCountsReportElidedFiles pins the QALAMIO-62 contract: every
// content-injecting pass reports how many files the model actually saw
// versus how many the context budget elided, and the counts travel both the
// progress channel and the pass log — so an empty result can never read as
// a clean bill of health.
func TestCoverageCountsReportElidedFiles(t *testing.T) {
	// Four hunk sections under a 1300-byte total budget: a, b, c fit
	// verbatim; d.go's leftover allowance cannot hold its section, so it
	// collapses to a [letsreview] marker. With content a, b, c — elided d.
	raw := diffSection("a.go", 8) + diffSection("b.go", 8) + diffSection("c.go", 8) + diffSection("d.go", 8)
	bounded := string(boundDiff([]byte(raw), 1300, 512))
	if !strings.Contains(bounded, "[letsreview] context budget: d.go omitted") {
		t.Fatalf("test setup: d.go must be elided by the budget, got:\n%s", bounded)
	}

	rc := BuildReviewContext(raw, 0)
	rc.recordContentCoverage([]byte(raw), []byte(bounded))
	with, elided := reviewContextCoverage(rc)
	if with != 3 || elided != 1 {
		t.Fatalf("review coverage = (%d, %d), want (3, 1)", with, elided)
	}

	p := NewPipeline(Options{})
	st, _, manifest, err := p.stageInputsFromRaw(raw)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	hydrated, err := HydrateLayersJSON(manifest, GroupingOutput{Layers: []GroupingLayer{{
		Title: "Changes",
		Files: []GroupingFile{{ID: "file-1"}, {ID: "file-2"}, {ID: "file-3"}, {ID: "file-4"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}

	_, descWith, descElided := describeContextJSON(bounded, manifest, hydrated)
	if descWith != 3 || descElided != 1 {
		t.Fatalf("describe coverage = (%d, %d), want (3, 1)", descWith, descElided)
	}

	layerDoc := BuildLayerContext(bounded, manifest, hydrated)
	diagramsWith, diagramsElided := layerContextCoverage(layerDoc)
	if diagramsWith != 3 || diagramsElided != 1 {
		t.Fatalf("diagrams coverage = (%d, %d), want (3, 1)", diagramsWith, diagramsElided)
	}

	var progress, passLog []string
	p2 := NewPipeline(Options{
		Progress:  func(msg string) { progress = append(progress, msg) },
		OnPassLog: func(pass PassName, chunk string) { passLog = append(passLog, string(pass)+"|"+chunk) },
	})
	p2.emitCoverage(PassReview, with, elided)
	want := "review coverage: 3 files with content, 1 elided"
	if len(progress) != 1 || progress[0] != want {
		t.Fatalf("progress = %q, want [%q]", progress, want)
	}
	if len(passLog) != 1 || passLog[0] != "review|"+want+"\n" {
		t.Fatalf("pass log = %q, want [%q]", passLog, "review|"+want+"\n")
	}
}

// TestCoverageLineRidesPassLogsEndToEnd drives the real pipeline with fake
// runners over a real diff and asserts the per-pass coverage lines land in
// the pass log and on the progress channel.
func TestCoverageLineRidesPassLogsEndToEnd(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	var mu sync.Mutex
	var progress []string
	logs := map[PassName]string{}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  30 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   cannedRunner{cannedLayers},
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
		Progress: func(msg string) {
			mu.Lock()
			defer mu.Unlock()
			progress = append(progress, msg)
		},
		OnPassLog: func(pass PassName, chunk string) {
			mu.Lock()
			defer mu.Unlock()
			logs[pass] += chunk
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	// The fixture diff is far under budget, so every injected file had
	// content: the coverage lines must say so explicitly.
	files := len(pipe.manifest.Files)
	if files == 0 {
		t.Fatal("test setup: fixture repo must yield a non-empty manifest")
	}
	for _, pass := range []PassName{PassDescribe, PassDiagrams, PassSecurity, PassReview} {
		want := fmt.Sprintf("%s coverage: %d %s with content, 0 elided", pass, files, pluralFiles(files))
		mu.Lock()
		inLog := strings.Contains(logs[pass], want)
		inProgress := slices.Contains(progress, want)
		mu.Unlock()
		if !inLog {
			t.Errorf("%s pass log missing %q, got %q", pass, want, logs[pass])
		}
		if !inProgress {
			t.Errorf("progress missing %q, got %q", want, progress)
		}
	}
}
