package layergen

// Run snapshots: each pipeline run owns an immutable identity — run ID,
// diff hash, policy hash, selected refs — and the exact bytes it reviewed.
// Retries reuse only that snapshot; a changed working tree can never mix
// generations or make old artifacts appear fresh. Refresh (a new Run)
// deliberately starts a new snapshot from the current working tree.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// RunSnapshot is the immutable identity of one pipeline run.
type RunSnapshot struct {
	DocumentsHash string    `json:"documentsHash,omitempty"`
	RunID         string    `json:"runId"`
	DiffHash      string    `json:"diffHash"`
	PolicyHash    string    `json:"policyHash"`
	BaseRef       string    `json:"baseRef,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
}

func newRunID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// policyHash fingerprints everything besides the diff that changes model
// behavior: the prompt templates, the shared policy, and the schema
// version. Retries that cross a policy change must not silently reuse
// artifacts from the old policy.
func policyHash() string {
	h := sha256.New()
	h.Write([]byte(reviewPolicy))
	h.Write([]byte(layeringPrompt))
	h.Write([]byte(securityPrompt))
	h.Write([]byte(reviewPrompt))
	fmt.Fprintf(h, "schema=%d", 1)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// runsRoot is the per-run directory layout under OutDir:
// runs/<runID>/{snapshot.json, review.diff, manifest.json}. Publishing to
// the OutDir root happens only after validation; the run directory is the
// provenance record.
func runsRoot(outDir string) string { return filepath.Join(outDir, "runs") }

// RunArtifactDir is the per-run directory holding the four artifact JSONs
// (QALAMIO-54): private retry state under the shared root's runs/<runID>/.
// The DB stores what the UI serves, so the shared root stops accumulating
// artifact files and old shared-dir layouts still serve as the legacy
// fallback.
func RunArtifactDir(outDir, runID string) string {
	return filepath.Join(runsRoot(outDir), runID)
}

// runArtifactDir places this run's artifact JSONs inside its snapshot
// directory. Only valid after staging (the snapshot exists); every pass
// runs post-staging.
func (p *Pipeline) runArtifactDir() string {
	return RunArtifactDir(p.opts.OutDir, p.snapshot.RunID)
}

// persistSnapshot records the run's identity and its exact bytes: the FULL
// rendered diff (the identity hash is HashDiff of these raw bytes — the
// staged model-facing file is a bounded view, never the provenance record)
// plus the staged manifest. Failures are best effort like all persistence
// here — they never break a running review, they only cost the retry its
// snapshot reuse (it falls back to a fresh run).
func persistSnapshot(outDir string, snap RunSnapshot, inputsDir string, rawDiff []byte) error {
	dir := filepath.Join(runsRoot(outDir), snap.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "review.diff"), rawDiff, 0o600); err != nil {
		return err
	}
	manifest, err := os.ReadFile(filepath.Join(inputsDir, "manifest.json"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o600); err != nil {
		return err
	}
	if snap.DocumentsHash != "" {
		docs, err := os.ReadFile(filepath.Join(inputsDir, "project-documents.json"))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "documents.json"), docs, 0o600); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "snapshot.json"), raw, 0o600)
}

// latestSnapshot returns the most recently created persisted run snapshot
// and the path of its exact diff bytes.
func latestSnapshot(outDir string) (RunSnapshot, string, bool) {
	entries, err := os.ReadDir(runsRoot(outDir))
	if err != nil {
		return RunSnapshot{}, "", false
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	// Run IDs are random; creation order comes from the snapshot files.
	sort.Slice(names, func(i, j int) bool { return names[i] < names[j] })
	for i := len(names) - 1; i >= 0; i-- {
		dir := filepath.Join(runsRoot(outDir), names[i])
		raw, err := os.ReadFile(filepath.Join(dir, "snapshot.json"))
		if err != nil {
			continue
		}
		var snap RunSnapshot
		if err := json.Unmarshal(raw, &snap); err != nil || snap.RunID == "" {
			continue
		}
		diffPath := filepath.Join(dir, "review.diff")
		if _, err := os.Stat(diffPath); err != nil {
			continue
		}
		return snap, diffPath, true
	}
	return RunSnapshot{}, "", false
}

// verifySnapshotBytes checks the persisted diff still hashes to the
// snapshot's identity — a corrupted or hand-edited run directory fails
// the retry instead of reviewing unknown bytes.
func verifySnapshotBytes(snap RunSnapshot, raw []byte) error {
	if got := HashDiff(string(raw)); got != snap.DiffHash {
		return fmt.Errorf("persisted snapshot %s no longer matches its diff (want hash %s, got %s); start a fresh run", snap.RunID, snap.DiffHash, got)
	}
	return nil
}

// resolveStatePath places the pipeline state inside the repo's real git
// storage. Worktrees share .git as a FILE, so joining <repo>/.git/...
// silently mis-places state there; `git rev-parse --git-path` resolves
// the per-worktree path. The plain join is only the fallback when git
// cannot answer. Repos are inspected, never initialized.
func resolveStatePath(repo string) string {
	return filepath.Join(resolveGitLetsreviewDir(repo), "state.json")
}

// DefaultRunDir is the private per-run artifact directory:
// <git letsreview dir>/runs/<runID>. QALAMIO-54: pass artifacts are retry
// state for one run, not advertised outputs — the DB stores what the UI
// serves, so nothing lands in a shared artifact directory.
func DefaultRunDir(repo, runID string) string {
	return filepath.Join(resolveGitLetsreviewDir(repo), "runs", runID)
}

// resolveGitLetsreviewDir resolves the repo's letsreview storage dir
// through git (worktree-safe); <repo>/.git/letsreview is the fallback.
func resolveGitLetsreviewDir(repo string) string {
	out, err := runGitPath(repo, "letsreview")
	if err == nil && out != "" {
		p := strings.TrimSpace(out)
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(repo, p)
	}
	return filepath.Join(repo, ".git", "letsreview")
}

func runGitPath(repo, name string) (string, error) {
	out, err := exec.Command("git", "-C", repo, "rev-parse", "--git-path", name).Output()
	if err != nil {
		return "", err
	}
	return string(out), nil
}
