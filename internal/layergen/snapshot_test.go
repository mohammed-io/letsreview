package layergen

// Snapshot-correctness tests: a retry must review the same immutable
// snapshot even when the working tree moved on; refresh (a new Run)
// starts a new snapshot. Generations can never mix.

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// scriptedRunner returns canned pass outputs by prompt marker and fails
// the security pass for the first failSecurity N calls.
type scriptedRunner struct {
	mu            sync.Mutex
	failSecurityN int
	securityCalls int
}

func (r *scriptedRunner) Run(ctx context.Context, prompt string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case strings.Contains(prompt, "coherent product capabilities"):
		return cannedLayers, nil
	case strings.Contains(prompt, "writes prose only"):
		return cannedDescribe, nil
	case strings.Contains(prompt, "attacker-controlled inputs"):
		r.securityCalls++
		if r.securityCalls <= r.failSecurityN {
			return "", errors.New("security pass exploded")
		}
		return cannedSecurity, nil
	default:
		return cannedReview, nil
	}
}

func TestRetryReusesSnapshotNotWorkingTree(t *testing.T) {
	repo := gitRepoWithChanges(t)
	outDir := t.TempDir()
	// Per-batch delivery: this fixture yields ONE security batch, so
	// failing security call 1 makes run A error while the retry's call
	// succeeds against the persisted snapshot.
	runner := &scriptedRunner{failSecurityN: 1}
	opts := Options{
		RepoPath: repo,
		OutDir:   outDir,
		Exec: map[PassName]AgentRunner{
			PassLayers: runner, PassDescribe: runner, PassSecurity: runner, PassReview: runner,
			PassDiagrams: runner,
		},
	}
	ctx := context.Background()

	// Run A: layers land, security fails.
	p := NewPipeline(opts)
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("expected run A to fail at the security pass")
	}
	snapA := p.Snapshot()
	if snapA.RunID == "" || snapA.DiffHash == "" {
		t.Fatalf("run A must own a snapshot identity: %+v", snapA)
	}
	persistedDiff := filepath.Join(runsRoot(outDir), snapA.RunID, "review.diff")
	rawA, err := os.ReadFile(persistedDiff)
	if err != nil {
		t.Fatalf("snapshot bytes not persisted: %v", err)
	}
	if !strings.Contains(string(rawA), "alpha") {
		t.Fatalf("snapshot must hold run A's diff, got: %s", rawA)
	}

	// The working tree moves on to generation B.
	f, err := os.OpenFile(filepath.Join(repo, "new.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("gamma\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Retry must review snapshot A's exact bytes: same run, same hash, no
	// gamma anywhere, and the retry completes against A's manifest.
	if _, err := p.Retry(ctx, ""); err != nil {
		t.Fatalf("retry should complete against snapshot A: %v", err)
	}
	snapRetry := p.Snapshot()
	if snapRetry.RunID != snapA.RunID || snapRetry.DiffHash != snapA.DiffHash {
		t.Fatalf("retry changed identity: %+v vs %+v", snapRetry, snapA)
	}
	rawRetry, err := os.ReadFile(persistedDiff)
	if err != nil || strings.Contains(string(rawRetry), "gamma") {
		t.Fatal("retry must not review the changed working tree")
	}
	if _, err := os.Stat(filepath.Join(RunArtifactDir(outDir, snapRetry.RunID), "findings-output.json")); err != nil {
		t.Fatalf("merged findings missing after retry: %v", err)
	}

	// Refresh: a new Run deliberately starts a new snapshot from the
	// current working tree.
	fresh := &scriptedRunner{}
	opts2 := opts
	opts2.Exec = map[PassName]AgentRunner{
		PassLayers: fresh, PassDescribe: fresh, PassSecurity: fresh, PassReview: fresh,
		PassDiagrams: cannedRunner{cannedDiagrams},
	}
	p2 := NewPipeline(opts2)
	if _, err := p2.Run(ctx); err != nil {
		t.Fatal(err)
	}
	snapB := p2.Snapshot()
	if snapB.RunID == snapA.RunID {
		t.Fatal("refresh must create a new run id")
	}
	rawB, err := os.ReadFile(filepath.Join(runsRoot(outDir), snapB.RunID, "review.diff"))
	if err != nil || !strings.Contains(string(rawB), "gamma") {
		t.Fatal("refresh must review the current working tree")
	}
}

func TestRetryFallsBackToFreshRunWhenSnapshotCorrupt(t *testing.T) {
	repo := gitRepoWithChanges(t)
	outDir := t.TempDir()
		// Per-batch delivery: failing every security batch makes the first
		// run error here, which is all these snapshot/retry scenarios need.
		runner := &scriptedRunner{failSecurityN: 12}
	opts := Options{
		RepoPath: repo,
		OutDir:   outDir,
		Exec: map[PassName]AgentRunner{
			PassLayers: runner, PassDescribe: runner, PassSecurity: runner, PassReview: runner,
			PassDiagrams: runner,
		},
	}
	ctx := context.Background()
	p := NewPipeline(opts)
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("expected failure")
	}
	snapA := p.Snapshot()
	diffPath := filepath.Join(runsRoot(outDir), snapA.RunID, "review.diff")
	if err := os.WriteFile(diffPath, []byte("tampered bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	// New pipeline (as the server would after a restart): no in-memory
	// snapshot, corrupted latest on disk → fresh run, not unknown bytes.
	fresh := &scriptedRunner{}
	opts.Exec = map[PassName]AgentRunner{
		PassLayers: fresh, PassDescribe: fresh, PassSecurity: fresh, PassReview: fresh,
		PassDiagrams: cannedRunner{cannedDiagrams},
	}
	p2 := NewPipeline(opts)
	if _, err := p2.Retry(ctx, ""); err != nil {
		t.Fatalf("retry should fall back to a fresh run: %v", err)
	}
	snapB := p2.Snapshot()
	if snapB.RunID == snapA.RunID {
		t.Fatal("corrupted snapshot must not be reused")
	}
}

func TestStatePathResolvesWorktreeStorage(t *testing.T) {
	repo := gitRepoWithChanges(t)
	// Plain repo: state lives under real git storage.
	p := DefaultStatePath(repo)
	if !strings.Contains(p, "letsreview") || !strings.Contains(p, "state.json") {
		t.Fatalf("state path malformed: %s", p)
	}
	// A linked worktree stores .git as a file; the resolved path must not
	// naively join <worktree>/.git/letsreview.
	wt := filepath.Join(t.TempDir(), "wt")
	if out, err := execCommand(repo, "worktree", "add", wt, "HEAD"); err != nil {
		t.Skipf("worktree creation unavailable: %v %s", err, out)
	}
	wp := DefaultStatePath(wt)
	if !strings.Contains(wp, "letsreview") {
		t.Fatalf("state must stay in the letsreview namespace: %s", wp)
	}
	if strings.HasPrefix(wp, filepath.Join(wt, ".git")+string(os.PathSeparator)) && !strings.Contains(wp, "worktrees") {
		t.Fatalf("worktree state mis-placed (would treat the .git file as a dir): %s", wp)
	}
}

// execCommand runs git in dir, returning combined output.
func execCommand(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// gitRepoWithLargeChange is gitRepoWithChanges with a changed file that
// blows past the model-facing diff budget, so bounding elides the staged
// view while the manifest stays built from the full raw diff.
func gitRepoWithLargeChange(t *testing.T) string {
	t.Helper()
	repo := gitRepoWithChanges(t)
	big := strings.Repeat("content line for budget testing\n", 20000) // ~660 KiB > maxDiffBytes
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	return repo
}

// TestRetryPersistsRawDiffForLargeDiffs pins the provenance contract for
// bounded runs: the identity hash is HashDiff of the FULL raw diff, so the
// persisted snapshot bytes must be that raw diff — never the bounded
// model-facing view, or every retry of a large diff fails verification.
func TestRetryPersistsRawDiffForLargeDiffs(t *testing.T) {
	repo := gitRepoWithLargeChange(t)
	outDir := t.TempDir()
		// Per-batch delivery: failing every security batch makes the first
		// run error here, which is all these snapshot/retry scenarios need.
		runner := &scriptedRunner{failSecurityN: 12}
	opts := Options{
		RepoPath: repo,
		OutDir:   outDir,
		Exec: map[PassName]AgentRunner{
			PassLayers: runner, PassDescribe: runner, PassSecurity: runner, PassReview: runner,
			PassDiagrams: runner,
		},
	}
	ctx := context.Background()

	p := NewPipeline(opts)
	if _, err := p.Run(ctx); err == nil {
		t.Fatalf("expected run to fail at the security pass; passes: %+v", p.Snapshot().Passes)
	}
	snapA := p.Snapshot()
	persisted := filepath.Join(runsRoot(outDir), snapA.RunID, "review.diff")
	rawPersisted, err := os.ReadFile(persisted)
	if err != nil {
		t.Fatalf("snapshot diff not persisted: %v", err)
	}
	if got := HashDiff(string(rawPersisted)); got != snapA.DiffHash {
		t.Fatalf("persisted snapshot bytes must hash to the run identity: want %s, got %s", snapA.DiffHash, got)
	}

	// The working tree moves on; the retry must still complete against the
	// snapshot's exact bytes.
	f, err := os.OpenFile(filepath.Join(repo, "new.txt"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("gamma\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Retry(ctx, ""); err != nil {
		t.Fatalf("retry should complete against snapshot A: %v", err)
	}
	if snap := p.Snapshot(); snap.RunID != snapA.RunID || snap.DiffHash != snapA.DiffHash {
		t.Fatalf("retry changed identity: %+v vs %+v", snap, snapA)
	}
	if _, err := os.Stat(filepath.Join(RunArtifactDir(outDir, snapA.RunID), "findings-output.json")); err != nil {
		t.Fatalf("merged findings missing after retry: %v", err)
	}
}

// TestRetryBlockedKeepsFailedStateVisible pins the retry failure order: a
// retry that cannot launch (corrupt snapshot, staging failure) fails before
// the per-pass reset, so the previous terminal state — with its error and
// Retry action — stays visible. Resetting first strands the passes in a
// dead "pending" that shows no error and offers no way forward.
func TestRetryBlockedKeepsFailedStateVisible(t *testing.T) {
	repo := gitRepoWithChanges(t)
	outDir := t.TempDir()
		// Per-batch delivery: failing every security batch makes the first
		// run error here, which is all these snapshot/retry scenarios need.
		runner := &scriptedRunner{failSecurityN: 12}
	opts := Options{
		RepoPath: repo,
		OutDir:   outDir,
		Exec: map[PassName]AgentRunner{
			PassLayers: runner, PassDescribe: runner, PassSecurity: runner, PassReview: runner,
			PassDiagrams: runner,
		},
	}
	ctx := context.Background()

	p := NewPipeline(opts)
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("expected failure")
	}
	before := p.Snapshot()
	if before.Overall != PassFailed {
		t.Fatalf("setup: expected failed overall, got %s", before.Overall)
	}

	// Corrupt the persisted diff so the live pipeline's retry cannot verify
	// its snapshot.
	if err := os.WriteFile(filepath.Join(runsRoot(outDir), before.RunID, "review.diff"), []byte("tampered bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Retry(ctx, ""); err == nil {
		t.Fatal("retry of a corrupted snapshot must fail")
	}
	after := p.Snapshot()
	if after.Overall != PassFailed {
		t.Fatalf("blocked retry must keep the failed state visible, got %s", after.Overall)
	}
	for _, pass := range after.Passes {
		if pass.Status == PassPending {
			t.Fatalf("pass %s stranded in pending by a blocked retry", pass.Name)
		}
	}
}
