package layergen

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// OnPassLog must capture every harness invocation's stdout — the raw agent
// output behind the CI-style pass logs — for each of the five passes.
func TestOnPassLogCapturesHarnessOutput(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	var mu sync.Mutex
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
		OnPassLog: func(pass PassName, chunk string) {
			mu.Lock()
			defer mu.Unlock()
			logs[pass] += chunk
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	for _, pass := range []PassName{PassLayers, PassDescribe, PassSecurity, PassReview} {
		got := logs[pass]
		if !strings.Contains(got, "[fake runner]") {
			t.Fatalf("%s log missing invocation header: %q", pass, got)
		}
		if strings.TrimSpace(strings.TrimPrefix(got, "[fake runner]")) == "" {
			t.Fatalf("%s log captured no output: %q", pass, got)
		}
	}
	// The layers log carries the model's raw JSON, not just the header.
	if !strings.Contains(logs[PassLayers], cannedLayers) {
		t.Fatalf("layers log lost the raw output, got %q", logs[PassLayers])
	}
}
