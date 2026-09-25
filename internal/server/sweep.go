package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/mohammed-io/letsreview/internal/store"
)

// SweepResult reports one swept branch: the run and session rows the
// branch delete cascaded away, and the comment rows that survived it
// (comments detach — session_id/branch_id go NULL — instead of being
// deleted, so history is only ever kept, never dropped).
type SweepResult struct {
	ProjectPath  string
	Branch       string
	Runs         int64
	Sessions     int64
	CommentsKept int64
}

// String renders the sweep log line: "swept <project path> <branch>:
// N runs, M sessions, K comments kept". The CLI's dry run reuses the
// counts with a "would sweep" verb instead.
func (r SweepResult) String() string {
	return fmt.Sprintf("swept %s %s: %d runs, %d sessions, %d comments kept",
		r.ProjectPath, r.Branch, r.Runs, r.Sessions, r.CommentsKept)
}

// SweepOptions tunes one sweep pass.
//
//   - Live performs the deletes. Without it (the CLI's default) the sweep
//     is a dry run: candidates are reported with their counts, nothing is
//     written.
//   - IncludeMerged also sweeps branches that still exist in their repo
//     but are fully merged into their base (main or master). The boot
//     sweep never sets it — merged-but-present branches keep their data
//     until the operator asks for --merged explicitly.
type SweepOptions struct {
	Live          bool
	IncludeMerged bool
}

// gitProbeTimeout bounds every per-branch git invocation. rev-parse and
// branch --merged are instant on healthy repos; the timeout only stops a
// wedged git (network filesystems, broken hooks) from hanging the boot.
const gitProbeTimeout = 10 * time.Second

// SweepBranches scans every branches row and deletes the rows whose branch
// ref no longer exists in the project's repo — the normal state after a
// merge plus branch delete — cascading that branch's pipeline runs (and
// their summaries/diagrams) and sessions (and their explanations/events)
// with them. The project row always stays; comment history always
// survives via the schema's ON DELETE SET NULL plus the branch_name
// snapshot.
//
// This is raw SQL through the embedded *sql.DB, the established seam for
// operations the store's state machines don't own (see recoverOrphanRuns
// and RemoveProject). Each swept branch is deleted in its own transaction
// after its counts are captured for the log line. A failed branch is
// logged and skipped so one bad row cannot block the rest; the first
// failure is returned.
func SweepBranches(db *store.DB, opts SweepOptions) ([]SweepResult, error) {
	rows, err := db.Query(`
		SELECT b.id, b.name, p.path
		FROM branches b
		JOIN projects p ON p.id = b.project_id
		ORDER BY p.path, b.name
	`)
	if err != nil {
		return nil, fmt.Errorf("sweep: list branches: %w", err)
	}
	type branchRow struct {
		id   int64
		name string
		path string
	}
	var candidates []branchRow
	for rows.Next() {
		var row branchRow
		if err := rows.Scan(&row.id, &row.name, &row.path); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sweep: scan branch row: %w", err)
		}
		candidates = append(candidates, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sweep: list branches: %w", err)
	}

	var swept []SweepResult
	var firstErr error
	for _, row := range candidates {
		if row.name == "" {
			continue // defensive: empty names are never swept
		}
		if !shouldSweep(context.Background(), row.path, row.name, opts.IncludeMerged) {
			continue
		}
		result, err := sweepBranchRow(db, row.id, row.path, row.name, opts.Live)
		if err != nil {
			fmt.Fprintf(os.Stderr, "letsreview: sweep %s %s: %v\n", row.path, row.name, err)
			if firstErr == nil {
				firstErr = fmt.Errorf("sweep branch %q of %s: %w", row.name, row.path, err)
			}
			continue
		}
		swept = append(swept, result)
	}
	return swept, firstErr
}

// shouldSweep decides one row: gone when the branch ref no longer
// resolves (including a missing repo directory — unverifiable means
// finished), merged when --merged is on and the branch is fully contained
// in its base, kept otherwise.
func shouldSweep(ctx context.Context, repoPath, name string, includeMerged bool) bool {
	if _, err := os.Stat(repoPath); err != nil {
		return true // repo directory missing: nothing is verifiable
	}
	ctx, cancel := context.WithTimeout(ctx, gitProbeTimeout)
	defer cancel()
	if branchRefExists(ctx, repoPath, name) {
		return includeMerged && branchMerged(ctx, repoPath, name)
	}
	return true
}

// sweepBranchRow captures the branch's counts (before the delete — the
// cascades empty the child tables) and, in live mode, deletes the row in
// its own transaction. CommentsKept counts every comment the cascade will
// detach: anchored to the branch, to one of its sessions, or to one of
// its runs. Dry runs return the counts untouched.
func sweepBranchRow(db *store.DB, branchID int64, path, name string, live bool) (SweepResult, error) {
	result := SweepResult{ProjectPath: path, Branch: name}
	err := db.QueryRow(`
		SELECT
			(SELECT COUNT(*) FROM pipeline_runs WHERE branch_id = ?),
			(SELECT COUNT(*) FROM sessions WHERE branch_id = ?),
			(SELECT COUNT(*) FROM comments
			 WHERE branch_id = ?
			    OR session_id IN (SELECT id FROM sessions WHERE branch_id = ?)
			    OR pipeline_run_id IN (SELECT id FROM pipeline_runs WHERE branch_id = ?))
	`, branchID, branchID, branchID, branchID, branchID).
		Scan(&result.Runs, &result.Sessions, &result.CommentsKept)
	if err != nil {
		return SweepResult{}, fmt.Errorf("count rows: %w", err)
	}
	if !live {
		return result, nil
	}
	tx, err := db.Begin()
	if err != nil {
		return SweepResult{}, fmt.Errorf("begin: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM branches WHERE id = ?`, branchID); err != nil {
		tx.Rollback()
		return SweepResult{}, fmt.Errorf("delete branch row: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return SweepResult{}, fmt.Errorf("commit branch delete: %w", err)
	}
	return result, nil
}

// branchRefExists reports whether refs/heads/<name> resolves in the repo
// (`git rev-parse --verify --quiet`; exit 1 = no such branch). Any other
// failure also reports false — the sweep's contract is "unverifiable
// means finished".
func branchRefExists(ctx context.Context, repoPath, name string) bool {
	cmd := exec.CommandContext(ctx, "git", "-C", repoPath,
		"rev-parse", "--verify", "--quiet", "refs/heads/"+name)
	return cmd.Run() == nil
}

// branchMerged reports whether name appears in `git branch --merged <base>`
// (fully contained in the base branch's history). Output lines carry
// worktree marks (`* ` current, `+ ` checked out elsewhere) that are
// stripped before the name comparison. A failed probe (neither main nor
// master exists, broken repo) is never merged.
func branchMerged(ctx context.Context, repoPath, name string) bool {
	base := ""
	for _, candidate := range []string{"main", "master"} {
		if branchRefExists(ctx, repoPath, candidate) {
			base = candidate
			break
		}
	}
	if base == "" {
		return false
	}
	out, err := exec.CommandContext(ctx, "git", "-C", repoPath, "branch", "--merged", base).Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimLeft(line, "*+ ")
		if line == name {
			return true
		}
	}
	return false
}

// sweepGoneBranchesAtBoot is the boot hook next to recoverOrphanRuns: on
// every server open, branches whose ref is gone from their repo (merged
// and deleted upstream, or the whole repo directory removed) lose their
// rows and cascaded run/session data. Never fatal — failures are logged
// and the server still boots, like the orphan repair.
func sweepGoneBranchesAtBoot(db *store.DB) {
	swept, err := SweepBranches(db, SweepOptions{Live: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: branch sweep: %v\n", err)
	}
	for _, result := range swept {
		fmt.Fprintf(os.Stderr, "letsreview: %s\n", result)
	}
}
