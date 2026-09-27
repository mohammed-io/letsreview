package layergen

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

// TestPipelinePersistsStateToFile runs the whole pipeline against a repo with
// a real .git directory and verifies the state machine lands in
// .git/letsreview/state.json with pass states, diff provenance, and artifact
// paths.
func TestPipelinePersistsStateToFile(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  10 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   cannedRunner{cannedLayers},
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("pipeline run: %v", err)
	}

	state, err := LoadPersistedState(DefaultStatePath(repo))
	if err != nil {
		t.Fatalf("load persisted state: %v", err)
	}
	if state.Overall != PassDone {
		t.Fatalf("expected overall done, got %q", state.Overall)
	}
	if len(state.Passes) != 5 {
		t.Fatalf("expected 5 passes, got %d", len(state.Passes))
	}
	for _, ps := range state.Passes {
		if ps.Status != PassDone {
			t.Fatalf("expected %s done, got %s", ps.Name, ps.Status)
		}
	}
	raw, err := gitdiff.Raw(context.Background(), gitdiff.Request{RepoPath: repo, Mode: gitdiff.ModeWorking})
	if err != nil {
		t.Fatalf("render diff: %v", err)
	}
	want := HashDiff(raw)
	if state.DiffHash != want {
		t.Fatalf("diff hash mismatch: got %q want %q", state.DiffHash, want)
	}
	if art := state.Artifacts["layers"]; filepath.Base(art.Path) != "layers-output.json" || art.DiffHash != want {
		t.Fatalf("unexpected layers artifact record: %+v", art)
	}
	if art := state.Artifacts["findings"]; filepath.Base(art.Path) != "findings-output.json" {
		t.Fatalf("unexpected findings artifact record: %+v", art)
	}

	// The persisted state converts back into the wire snapshot.
	status := state.Status()
	if status.Overall != PassDone || status.DiffHash != want || len(status.Passes) != 5 {
		t.Fatalf("status round-trip mismatch: %+v", status)
	}
}

// TestPipelinePersistSkipsWithoutGitDir keeps persistence silent when the
// repo path has no .git directory (e.g. bare placeholder or tests).
func TestPipelinePersistSkipsWithoutGitDir(t *testing.T) {
	repo := t.TempDir() // no .git inside
	out := filepath.Join(t.TempDir(), "out")
	diffFile := filepath.Join(t.TempDir(), "x.diff")
	// A real diff shape: strict validation requires the manifest paths,
	// counts, and anchors to line up with the canned pass outputs.
	if err := os.WriteFile(diffFile, []byte("diff --git a/new.txt b/new.txt\nnew file mode 100644\n--- /dev/null\n+++ b/new.txt\n@@ -0,0 +1,2 @@\n+alpha\n+beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		DiffFile: diffFile,
		Timeout:  10 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   cannedRunner{cannedLayers},
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("pipeline run: %v", err)
	}
	if _, err := os.Stat(DefaultStatePath(repo)); !os.IsNotExist(err) {
		t.Fatalf("expected no state file without .git, got err=%v", err)
	}
}

// TestPipelinePersistsFailure ensures a failed pass is recorded on disk so a
// restart still shows the failure instead of a fresh idle state.
func TestPipelinePersistsFailure(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := filepath.Join(t.TempDir(), "out")
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  10 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers: stubRunner{err: context.DeadlineExceeded},
		},
	})
	if _, err := pipe.Run(context.Background()); err == nil {
		t.Fatal("expected pipeline to fail")
	}
	state, err := LoadPersistedState(DefaultStatePath(repo))
	if err != nil {
		t.Fatalf("load persisted state: %v", err)
	}
	if state.Overall != PassFailed {
		t.Fatalf("expected overall failed, got %q", state.Overall)
	}
	if state.Passes[0].Status != PassFailed || state.Passes[0].Error == "" {
		t.Fatalf("expected failed layers pass with error, got %+v", state.Passes[0])
	}
}

// stubRunner always fails; used for the failure-persistence test.
type stubRunner struct{ err error }

func (s stubRunner) Run(ctx context.Context, prompt string) (string, error) {
	return "", s.err
}
