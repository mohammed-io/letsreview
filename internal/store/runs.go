package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PipelineRun lifecycle states (schema §1, pipeline_runs.state). The state
// machine is bound in UpdatePipelineRunState: running is the only source
// state, and ready/errored/successful are terminal.
const (
	RunRunning    = "running"    // executing harness passes
	RunReady      = "ready"      // finished without an AI run (empty-diff skip, artifact serve)
	RunErrored    = "errored"    // a pass failed after retries; error_message set
	RunSuccessful = "successful" // passes done, artifacts merged
)

// MaxRawOutputBytes bounds pipeline_runs.raw_output. AppendPipelineOutput
// keeps the trailing bytes once the cap is reached: harness failures surface
// at the end of stdout, so the tail is the part worth keeping.
const MaxRawOutputBytes = 1 << 20 // 1 MiB

// PassState mirrors internal/layergen's per-pass record (same JSON tags)
// without importing it: this package stays dependency-free and the server
// adapter converts at the boundary. pipeline_runs.passes stores a JSON
// array of this shape.
type PassState struct {
	Name       string    `json:"name"`
	Title      string    `json:"title,omitempty"`
	Status     string    `json:"status"`
	Harness    string    `json:"harness"`
	Model      string    `json:"model"`
	Attempt    int       `json:"attempt"`
	StartedAt  time.Time `json:"startedAt,omitempty"`
	FinishedAt time.Time `json:"finishedAt,omitempty"`
	DurationMs int64     `json:"durationMs"`
	Error      string    `json:"error,omitempty"`
}

// PipelineRun mirrors schema §1 pipeline_runs. StartedAt is set when the run
// begins executing; ErroredAt/SuccessAt only on the corresponding terminal
// state (ready has no timestamp column); PID is 0 on terminal states.
type PipelineRun struct {
	ID           int64
	RunID        string
	ProjectID    string
	BranchID     int64
	State        string
	ErrorMessage string
	RawOutput    string
	PID          int
	DiffHash     string
	BaseRef      string
	HeadCommit   string
	Passes       json.RawMessage
	CreatedAt    time.Time
	StartedAt    *time.Time
	ErroredAt    *time.Time
	SuccessAt    *time.Time
}

// RunStateUpdate carries the optional side fields of a state transition.
type RunStateUpdate struct {
	// ErrorMessage is stored in error_message alongside the transition
	// (used for running → errored).
	ErrorMessage string
}

// RunStateOption customizes UpdatePipelineRunState.
type RunStateOption func(*RunStateUpdate)

// WithErrorMessage records msg in pipeline_runs.error_message as part of the
// transition.
func WithErrorMessage(msg string) RunStateOption {
	return func(u *RunStateUpdate) { u.ErrorMessage = msg }
}

// runColumns lists pipeline_runs columns in scan order.
const runColumns = `id, run_id, project_id, branch_id, state, error_message,` +
	` raw_output, pid, diff_hash, base_ref, head_commit, passes, created_at,` +
	` started_at, errored_at, success_at`

// CreatePipelineRun inserts run and returns its row id. Empty State defaults
// to RunRunning, nil Passes to the empty pass list, and a zero CreatedAt to
// now. run_id is unique; reusing one errors.
func (d *DB) CreatePipelineRun(run PipelineRun) (int64, error) {
	state := run.State
	if state == "" {
		state = RunRunning
	}
	passes := run.Passes
	if len(passes) == 0 {
		passes = json.RawMessage("[]")
	}
	createdAt := run.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	createdAt = createdAt.UTC().Truncate(time.Second)

	var started any
	if run.StartedAt != nil {
		started = run.StartedAt.UTC().Truncate(time.Second).Unix()
	}

	res, err := d.Exec(`
		INSERT INTO pipeline_runs
			(run_id, project_id, branch_id, state, error_message, raw_output,
			 pid, diff_hash, base_ref, head_commit, passes, created_at, started_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, run.RunID, run.ProjectID, run.BranchID, state, run.ErrorMessage, run.RawOutput,
		run.PID, run.DiffHash, run.BaseRef, run.HeadCommit, []byte(passes), createdAt.Unix(), started)
	if err != nil {
		return 0, fmt.Errorf("store: create run %s: %w", run.RunID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("store: create run %s: row id: %w", run.RunID, err)
	}
	return id, nil
}

// UpdatePipelineRunState moves run row runRowID into newState. The state
// machine (bound here, schema §1) has exactly three legal edges, all from
// running:
//
//	running → successful: success_at = now, pid = 0
//	running → errored:    errored_at = now, pid = 0, optional error message
//	running → ready:      pid = 0 (finished without an AI run; the schema
//	                      has no timestamp column for this terminal state)
//
// Anything else — a terminal source state, running → running, an unknown
// target, or an unknown run row — is rejected without touching the row:
// ErrInvalidTransition for state-machine violations, ErrNotFound for a
// missing row.
func (d *DB) UpdatePipelineRunState(runRowID int64, newState string, opts ...RunStateOption) error {
	switch newState {
	case RunReady, RunErrored, RunSuccessful:
	default:
		return fmt.Errorf("%w: unknown target state %q", ErrInvalidTransition, newState)
	}

	var upd RunStateUpdate
	for _, opt := range opts {
		opt(&upd)
	}

	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("store: begin run state update: %w", err)
	}
	defer tx.Rollback() // no-op after Commit

	var state string
	err = tx.QueryRow(`SELECT state FROM pipeline_runs WHERE id = ?`, runRowID).Scan(&state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: run row %d: %w", runRowID, ErrNotFound)
	case err != nil:
		return fmt.Errorf("store: read run row %d state: %w", runRowID, err)
	}
	if state != RunRunning {
		return fmt.Errorf("%w: run %d is %q, only a running run may finish",
			ErrInvalidTransition, runRowID, state)
	}

	now := time.Now().UTC().Unix()
	if _, err := tx.Exec(`
		UPDATE pipeline_runs SET
			state = ?,
			pid = 0,
			success_at = CASE WHEN ? = 'successful' THEN ? ELSE success_at END,
			errored_at = CASE WHEN ? = 'errored' THEN ? ELSE errored_at END,
			error_message = CASE WHEN ? <> '' THEN ? ELSE error_message END
		WHERE id = ?
	`, newState, newState, now, newState, now, upd.ErrorMessage, upd.ErrorMessage, runRowID,
	); err != nil {
		return fmt.Errorf("store: transition run %d to %q: %w", runRowID, newState, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit run %d transition: %w", runRowID, err)
	}
	return nil
}

// AppendPipelineOutput appends chunk to the run's raw_output harness
// capture, keeping at most the trailing MaxRawOutputBytes (byte-trimmed at
// the cut, which may split a multi-byte rune). Unknown run rows are
// ErrNotFound.
func (d *DB) AppendPipelineOutput(runRowID int64, chunk string) error {
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("store: begin output append: %w", err)
	}
	defer tx.Rollback() // no-op after Commit

	var existing string
	err = tx.QueryRow(`SELECT raw_output FROM pipeline_runs WHERE id = ?`, runRowID).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: run row %d: %w", runRowID, ErrNotFound)
	case err != nil:
		return fmt.Errorf("store: read run row %d output: %w", runRowID, err)
	}

	combined := existing + chunk
	if over := len(combined) - MaxRawOutputBytes; over > 0 {
		combined = combined[over:]
	}
	if _, err := tx.Exec(`UPDATE pipeline_runs SET raw_output = ? WHERE id = ?`,
		combined, runRowID); err != nil {
		return fmt.Errorf("store: append run %d output: %w", runRowID, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit run %d output append: %w", runRowID, err)
	}
	return nil
}

// SetPipelinePasses replaces the run's stored []PassState JSON. nil stores
// the empty list; input that is not valid JSON is rejected before it can
// corrupt the column. Unknown run rows are ErrNotFound.
func (d *DB) SetPipelinePasses(runRowID int64, passes json.RawMessage) error {
	if len(passes) == 0 {
		passes = json.RawMessage("[]")
	}
	if !json.Valid(passes) {
		return fmt.Errorf("store: set passes for run %d: not valid JSON", runRowID)
	}
	return updateOne(d, "set passes",
		`UPDATE pipeline_runs SET passes = ? WHERE id = ?`, []byte(passes), runRowID)
}

// ListRuns returns the project's runs newest-first (created_at DESC, row id
// DESC as the same-second tiebreak). A positive limit caps the result;
// zero or negative means unlimited.
func (d *DB) ListRuns(projectID string, limit int) ([]PipelineRun, error) {
	if limit <= 0 {
		limit = -1 // SQLite: negative LIMIT = no upper bound
	}
	rows, err := d.Query(`
		SELECT `+runColumns+`
		FROM pipeline_runs
		WHERE project_id = ?
		ORDER BY created_at DESC, id DESC
		LIMIT ?
	`, projectID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list runs of %s: %w", projectID, err)
	}
	defer rows.Close()

	var out []PipelineRun
	for rows.Next() {
		r, err := scanRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRunByRunID returns the run with the given layergen RunSnapshot run_id,
// or ErrNotFound.
func (d *DB) GetRunByRunID(runID string) (PipelineRun, error) {
	r, err := scanRun(d.QueryRow(`
		SELECT `+runColumns+`
		FROM pipeline_runs
		WHERE run_id = ?
	`, runID).Scan)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return PipelineRun{}, fmt.Errorf("store: run %s: %w", runID, ErrNotFound)
	case err != nil:
		return PipelineRun{}, fmt.Errorf("store: get run %s: %w", runID, err)
	}
	return r, nil
}

func scanRun(scan func(...any) error) (PipelineRun, error) {
	var r PipelineRun
	targets, finish := runScanTargets(&r)
	if err := scan(targets...); err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return PipelineRun{}, err // caller wraps as ErrNotFound
		case err != nil:
			return PipelineRun{}, fmt.Errorf("store: scan run: %w", err)
		}
	}
	finish()
	return r, nil
}

// runScanTargets returns the scan targets for runColumns plus the finish
// step that converts the Unix-seconds columns. Shared by plain run scans
// and joins that append extra columns (LatestRunArtifact).
func runScanTargets(r *PipelineRun) ([]any, func()) {
	var created int64
	var started, errored, success sql.NullInt64
	targets := []any{&r.ID, &r.RunID, &r.ProjectID, &r.BranchID, &r.State, &r.ErrorMessage,
		&r.RawOutput, &r.PID, &r.DiffHash, &r.BaseRef, &r.HeadCommit, &r.Passes, &created,
		&started, &errored, &success}
	return targets, func() {
		r.CreatedAt = time.Unix(created, 0).UTC()
		r.StartedAt = nullUnixTime(started)
		r.ErroredAt = nullUnixTime(errored)
		r.SuccessAt = nullUnixTime(success)
	}
}

// nullUnixTime converts a nullable Unix-seconds column to a UTC time
// pointer, nil while NULL.
func nullUnixTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

// GetRawOutput returns the run's raw_output harness capture. Unknown run
// rows are ErrNotFound.
func (d *DB) GetRawOutput(runRowID int64) (string, error) {
	var raw string
	err := d.QueryRow(`SELECT raw_output FROM pipeline_runs WHERE id = ?`, runRowID).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("store: run row %d: %w", runRowID, ErrNotFound)
	case err != nil:
		return "", fmt.Errorf("store: read run %d output: %w", runRowID, err)
	}
	return raw, nil
}

// SetRawOutput overwrites the run's raw_output — the terminal write that
// replaces the in-flight trailing window with its bounded durable form.
// Unknown run rows are ErrNotFound.
func (d *DB) SetRawOutput(runRowID int64, raw string) error {
	return updateOne(d, "set run output",
		`UPDATE pipeline_runs SET raw_output = ? WHERE id = ?`, raw, runRowID)
}
