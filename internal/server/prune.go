package server

import (
	"fmt"
	"os"
	"time"

	"github.com/mohammed-io/letsreview/internal/store"
)

// Pipeline-run retention. A run is retained when it is among the newest
// DefaultRunKeep of its project OR it was created within the last
// DefaultRunDays days; everything else is deleted. The delete cascades to
// the run's summaries and diagrams (schema FK ON DELETE CASCADE); comment
// rows survive detached (comments.pipeline_run_id is ON DELETE SET NULL).
// Review events are session-scoped, not run-scoped, so retention never
// touches them.
const (
	DefaultRunKeep = 20 // newest runs per project that always stay
	DefaultRunDays = 30 // age window (days) that also keeps a run
)

// RetentionPolicy is the retention rule: keep the newest Keep runs of a
// project and every run created within the last Days days. Negative values
// mean "none" for that leg; a policy with both legs empty is treated as the
// shipped defaults so no caller can wipe a project's history by accident.
type RetentionPolicy struct {
	Keep int
	Days int
}

// DefaultRetentionPolicy returns the shipped rule: 20 newest runs per
// project plus anything newer than 30 days.
func DefaultRetentionPolicy() RetentionPolicy {
	return RetentionPolicy{Keep: DefaultRunKeep, Days: DefaultRunDays}
}

// normalize fills both-empty policies with the shipped defaults and clamps
// negative legs to zero (a SQLite LIMIT of -1 would mean unlimited).
func (p RetentionPolicy) normalize() RetentionPolicy {
	if p.Keep <= 0 && p.Days <= 0 {
		return DefaultRetentionPolicy()
	}
	if p.Keep < 0 {
		p.Keep = 0
	}
	if p.Days < 0 {
		p.Days = 0
	}
	return p
}

// PruneOptions tunes one retention pass. Live performs the deletes — the
// zero Live value is a dry run, like the sweep. Now bounds "created within
// the last Days days"; zero means time.Now (tests pin it).
type PruneOptions struct {
	Live   bool
	Policy RetentionPolicy
	Now    time.Time
}

// PruneResult reports one project's retention pass. Pruned counts the rows
// deleted (live) or that would go (dry run); Kept is what survives.
type PruneResult struct {
	ProjectID   string
	ProjectPath string
	Runs        int64
	Pruned      int64
	Kept        int64
}

// String renders the live log line: "pruned <project path>: N of M run(s)
// deleted, K kept". The CLI's dry run reuses the counts with a "would
// prune" verb, the same split the sweep uses.
func (r PruneResult) String() string {
	return fmt.Sprintf("pruned %s: %d of %d run(s) deleted, %d kept",
		r.ProjectPath, r.Pruned, r.Runs, r.Kept)
}

// pruneCandidateWhere selects the runs of one project that are neither
// among its newest Keep (created_at DESC, id DESC — the same ordering
// ListRuns reports) nor created within the age window.
const pruneCandidateWhere = `
WHERE project_id = ?
  AND created_at < ?
  AND id NOT IN (
	SELECT id FROM pipeline_runs
	WHERE project_id = ?
	ORDER BY created_at DESC, id DESC
	LIMIT ?
  )`

// PrunePipelineRuns applies the retention policy to every project. Each
// project is counted and (in live mode) deleted inside one transaction, so
// the reported counts always describe exactly what went. A failing project
// is logged and skipped so one bad row cannot block the rest; the first
// failure is returned after the pass.
func PrunePipelineRuns(db *store.DB, opts PruneOptions) ([]PruneResult, error) {
	rows, err := db.Query(`SELECT id, path FROM projects ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("prune: list projects: %w", err)
	}
	type projectRow struct {
		id   string
		path string
	}
	var projects []projectRow
	for rows.Next() {
		var p projectRow
		if err := rows.Scan(&p.id, &p.path); err != nil {
			rows.Close()
			return nil, fmt.Errorf("prune: scan project row: %w", err)
		}
		projects = append(projects, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("prune: list projects: %w", err)
	}

	var results []PruneResult
	var firstErr error
	for _, p := range projects {
		result, err := PruneProjectRuns(db, p.id, opts)
		if err != nil {
			fmt.Fprintf(os.Stderr, "letsreview: prune runs of %s: %v\n", p.path, err)
			if firstErr == nil {
				firstErr = fmt.Errorf("prune runs of %s: %w", p.path, err)
			}
			continue
		}
		result.ProjectPath = p.path
		results = append(results, result)
	}
	return results, firstErr
}

// PruneProjectRuns applies the retention policy to one project's
// pipeline_runs rows. Dry runs return the counts untouched.
func PruneProjectRuns(db *store.DB, projectID string, opts PruneOptions) (PruneResult, error) {
	policy := opts.Policy.normalize()
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	// created_at is INTEGER unix seconds (schema convention); a run exactly
	// at the window edge counts as "within" and stays.
	cutoff := now.UTC().AddDate(0, 0, -policy.Days).Unix()

	result := PruneResult{ProjectID: projectID}
	tx, err := db.Begin()
	if err != nil {
		return result, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() // no-op after Commit

	if err := tx.QueryRow(`SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, projectID).
		Scan(&result.Runs); err != nil {
		return result, fmt.Errorf("count runs: %w", err)
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM pipeline_runs `+pruneCandidateWhere,
		projectID, cutoff, projectID, policy.Keep).Scan(&result.Pruned); err != nil {
		return result, fmt.Errorf("count prune candidates: %w", err)
	}
	result.Kept = result.Runs - result.Pruned
	if !opts.Live {
		return result, nil
	}
	if _, err := tx.Exec(`DELETE FROM pipeline_runs `+pruneCandidateWhere,
		projectID, cutoff, projectID, policy.Keep); err != nil {
		return result, fmt.Errorf("delete pruned runs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return result, fmt.Errorf("commit prune: %w", err)
	}
	return result, nil
}

// pruneRunsForProject is the terminal-write trigger: every run the adapter
// moves to a terminal state applies the shipped retention to its project.
// Best-effort — a retention failure is logged and the run's own outcome is
// never affected.
func (s *Server) pruneRunsForProject(projectID string) {
	if projectID == "" {
		return
	}
	result, err := PruneProjectRuns(s.store.db, projectID, PruneOptions{
		Live:   true,
		Policy: DefaultRetentionPolicy(),
		Now:    time.Now(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: prune runs of %s: %v\n", projectID, err)
		return
	}
	if result.Pruned > 0 {
		fmt.Fprintf(os.Stderr, "letsreview: retention %s\n", result)
	}
}

// pruneRunsAtBoot is the boot hook after the gone-branch sweep: the shipped
// retention policy (20 newest per project, plus anything newer than 30
// days) is applied to every project on every server open. Never fatal —
// failures are logged and the server still boots, like the other boot
// repairs. With LETSREVIEW_PIPELINE_DEBUG=1 it also reports the surviving
// run count and the database file size.
func pruneRunsAtBoot(db *store.DB) {
	results, err := PrunePipelineRuns(db, PruneOptions{
		Live:   true,
		Policy: DefaultRetentionPolicy(),
		Now:    time.Now(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: run retention prune: %v\n", err)
	}
	for _, result := range results {
		if result.Pruned > 0 {
			fmt.Fprintf(os.Stderr, "letsreview: %s\n", result)
		}
	}
	if debugPipeline {
		var total, projects int64
		_ = db.QueryRow(`SELECT COUNT(*) FROM pipeline_runs`).Scan(&total)
		_ = db.QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&projects)
		size := int64(-1)
		if st, err := os.Stat(db.Path()); err == nil {
			size = st.Size()
		}
		fmt.Fprintf(os.Stderr, "[pipeline-debug] boot prune: %d pipeline run(s) across %d project(s); db %s (%d bytes)\n",
			total, projects, db.Path(), size)
	}
}
