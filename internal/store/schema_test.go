package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// base is a fixed epoch for deterministic timestamps.
var base = time.Unix(1_700_000_000, 0).UTC()

// openStores returns one :memory: and one temp-file store, both migrated
// from the shipped 0001_init.sql (nil FS = embedded migrations).
func openStores(t *testing.T) []struct {
	name string
	db   *DB
} {
	t.Helper()
	return []struct {
		name string
		db   *DB
	}{
		{"memory", openAt(t, ":memory:", nil)},
		{"file", openFile(t, nil)},
	}
}

func seedProjectBranch(t *testing.T, db *DB, path, branch string) (string, int64) {
	t.Helper()
	projectID, _, err := db.UpsertProject(path, "main", ProjectActive)
	if err != nil {
		t.Fatalf("seed project %s: %v", path, err)
	}
	b, err := db.UpsertBranch(projectID, branch)
	if err != nil {
		t.Fatalf("seed branch %s: %v", branch, err)
	}
	return projectID, b.ID
}

func seedRun(t *testing.T, db *DB, projectID string, branchID int64, runID string, createdAt time.Time) int64 {
	t.Helper()
	id, err := db.CreatePipelineRun(PipelineRun{
		RunID:     runID,
		ProjectID: projectID,
		BranchID:  branchID,
		CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatalf("seed run %s: %v", runID, err)
	}
	return id
}

// seedRunWithState seeds a run and forces its state/pid directly, bypassing
// the guarded transition API (only running is reachable through it).
func seedRunWithState(t *testing.T, db *DB, projectID string, branchID int64, runID, state string, pid int) int64 {
	t.Helper()
	id := seedRun(t, db, projectID, branchID, runID, base)
	if state != RunRunning || pid != 0 {
		if _, err := db.Exec(`UPDATE pipeline_runs SET state = ?, pid = ? WHERE id = ?`,
			state, pid, id); err != nil {
			t.Fatalf("force run %s to %q: %v", runID, state, err)
		}
	}
	return id
}

func TestSchemaAppliedFromEmbeddedFS(t *testing.T) {
	db := openAt(t, ":memory:", nil)

	if got := mustVersion(t, db); got != 6 {
		t.Fatalf("Version() = %d, want 6 (0001 + v2 ensure + v3 pass logs + v4 run content + v5 identity + v6 pass inputs)", got)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM migrations WHERE version = 1`).Scan(&name); err != nil {
		t.Fatalf("read migrations row: %v", err)
	}
	if name != "0001_init.sql" {
		t.Fatalf("migrations.name = %q, want 0001_init.sql", name)
	}
	if err := db.QueryRow(`SELECT name FROM migrations WHERE version = 2`).Scan(&name); err != nil {
		t.Fatalf("read v2 migrations row: %v", err)
	}
	if name != "0002_go" {
		t.Fatalf("migrations.name = %q, want 0002_go", name)
	}
	if err := db.QueryRow(`SELECT name FROM migrations WHERE version = 3`).Scan(&name); err != nil {
		t.Fatalf("read v3 migrations row: %v", err)
	}
	if name != "0003_pass_logs.sql" {
		t.Fatalf("migrations.name = %q, want 0003_pass_logs.sql", name)
	}
	for _, obj := range []struct{ kind, name string }{
		{"table", "projects"},
		{"table", "branches"},
		{"table", "pipeline_runs"},
		{"index", "idx_pipeline_runs_project"},
		{"index", "idx_pipeline_runs_branch"},
		{"table", "sessions"},
		{"table", "summaries"},
		{"table", "comments"},
		{"table", "explanations"},
		{"table", "explanation_requests"},
		{"table", "events"},
		{"index", "idx_summaries_run"},
		{"index", "idx_summaries_anchor"},
		{"index", "idx_comments_session"},
		{"index", "idx_comments_unresolved"},
		{"index", "idx_events_project"},
	} {
		var n int64
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`, obj.kind, obj.name,
		).Scan(&n); err != nil || n != 1 {
			t.Fatalf("schema object %s %q missing (n=%d err=%v)", obj.kind, obj.name, n, err)
		}
	}
}

func TestForeignKeyCascades(t *testing.T) {
	for _, tt := range openStores(t) {
		t.Run(tt.name, func(t *testing.T) {
			db := tt.db

			// Deleting a project cascades its branches and runs.
			pid, bid := seedProjectBranch(t, db, "/repos/cascade", "main")
			seedRun(t, db, pid, bid, "aaaa0001", base)

			if _, err := db.Exec(`DELETE FROM projects WHERE id = ?`, pid); err != nil {
				t.Fatalf("delete project: %v", err)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM projects`); got != 0 {
				t.Fatalf("projects rows = %d, want 0", got)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM branches`); got != 0 {
				t.Fatalf("branches rows after project delete = %d, want 0 (cascade)", got)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM pipeline_runs`); got != 0 {
				t.Fatalf("runs rows after project delete = %d, want 0 (cascade)", got)
			}

			// Deleting a branch cascades only that branch's runs.
			pid, b1 := seedProjectBranch(t, db, "/repos/keep", "main")
			b2, err := db.UpsertBranch(pid, "feature")
			if err != nil {
				t.Fatalf("seed second branch: %v", err)
			}
			seedRun(t, db, pid, b1, "bbbb0001", base)
			seedRun(t, db, pid, b2.ID, "bbbb0002", base)

			if _, err := db.Exec(`DELETE FROM branches WHERE id = ?`, b1); err != nil {
				t.Fatalf("delete branch: %v", err)
			}
			if _, err := db.GetBranch(pid, "main"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("GetBranch after delete = %v, want ErrNotFound", err)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, pid); got != 1 {
				t.Fatalf("runs rows after branch delete = %d, want 1 (other branch's run survives)", got)
			}
			if _, err := db.GetRunByRunID("bbbb0002"); err != nil {
				t.Fatalf("surviving run missing: %v", err)
			}
		})
	}
}

func TestCheckConstraints(t *testing.T) {
	db := openAt(t, ":memory:", nil)

	tests := []struct {
		name string
		exec func() error
	}{
		{
			name: "projects.state raw insert",
			exec: func() error {
				_, err := db.Exec(
					`INSERT INTO projects (id, path, state) VALUES ('x1', '/repos/x', 'frozen')`)
				return err
			},
		},
		{
			name: "pipeline_runs.state raw insert",
			exec: func() error {
				pid, bid := seedProjectBranch(t, db, "/repos/check", "main")
				_, err := db.Exec(
					`INSERT INTO pipeline_runs (run_id, project_id, branch_id, state)
					 VALUES ('cccc0001', ?, ?, 'exploded')`, pid, bid)
				return err
			},
		},
		{
			name: "SetProjectState rejects unknown state",
			exec: func() error {
				pid, _ := seedProjectBranch(t, db, "/repos/check2", "main")
				return db.SetProjectState(pid, "hoth")
			},
		},
		{
			name: "duplicate run_id",
			exec: func() error {
				pid, bid := seedProjectBranch(t, db, "/repos/check3", "main")
				if _, err := db.CreatePipelineRun(PipelineRun{
					RunID: "cccc0002", ProjectID: pid, BranchID: bid, CreatedAt: base,
				}); err != nil {
					return err
				}
				_, err := db.CreatePipelineRun(PipelineRun{
					RunID: "cccc0002", ProjectID: pid, BranchID: bid, CreatedAt: base,
				})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.exec()
			if err == nil {
				t.Fatal("constraint violation must surface as an error")
			}
			if !strings.Contains(strings.ToLower(err.Error()), "constraint failed") {
				t.Fatalf("error %q is not a constraint failure", err)
			}
		})
	}
}

func TestUpdatePipelineRunState(t *testing.T) {
	tests := []struct {
		name       string
		from       string
		fromPID    int
		to         string
		opts       []RunStateOption
		wantErr    error
		wantState  string
		wantPID    int
		wantErroAt bool // errored_at set
		wantSuccAt bool // success_at set
		wantErrMsg string
	}{
		{
			name: "running to successful", from: RunRunning, to: RunSuccessful,
			wantState: RunSuccessful, wantPID: 0, wantSuccAt: true,
		},
		{
			name: "running to errored with message", from: RunRunning, to: RunErrored,
			opts:      []RunStateOption{WithErrorMessage("boom")},
			wantState: RunErrored, wantPID: 0, wantErroAt: true, wantErrMsg: "boom",
		},
		{
			name: "running to errored keeps empty message", from: RunRunning, to: RunErrored,
			wantState: RunErrored, wantPID: 0, wantErroAt: true,
		},
		{
			name: "running to ready has no terminal timestamp", from: RunRunning, to: RunReady,
			wantState: RunReady, wantPID: 0,
		},
		{
			name: "successful to running rejected", from: RunSuccessful, fromPID: 7777, to: RunRunning,
			wantErr: ErrInvalidTransition, wantState: RunSuccessful, wantPID: 7777, wantSuccAt: true,
		},
		{
			name: "errored to successful rejected", from: RunErrored, fromPID: 7777, to: RunSuccessful,
			opts:    []RunStateOption{WithErrorMessage("late")},
			wantErr: ErrInvalidTransition, wantState: RunErrored, wantPID: 7777, wantErroAt: true,
		},
		{
			name: "ready to successful rejected", from: RunReady, fromPID: 7777, to: RunSuccessful,
			wantErr: ErrInvalidTransition, wantState: RunReady, wantPID: 7777,
		},
		{
			name: "running to running rejected", from: RunRunning, to: RunRunning,
			wantErr: ErrInvalidTransition, wantState: RunRunning,
		},
		{
			name: "unknown target rejected", from: RunRunning, to: "finished",
			wantErr: ErrInvalidTransition, wantState: RunRunning,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := openAt(t, ":memory:", nil)
			pid, bid := seedProjectBranch(t, db, "/repos/state", "main")
			rowID := seedRunWithState(t, db, pid, bid, "dddd0001", tt.from, tt.fromPID)

			err := db.UpdatePipelineRunState(rowID, tt.to, tt.opts...)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("UpdatePipelineRunState(%d, %q) error = %v, want %v",
						rowID, tt.to, err, tt.wantErr)
				}
				got, gerr := db.GetRunByRunID("dddd0001")
				if gerr != nil {
					t.Fatalf("reload run: %v", gerr)
				}
				if got.State != tt.wantState || got.PID != tt.wantPID {
					t.Fatalf("rejected transition changed the row: state %q pid %d, want %q/%d",
						got.State, got.PID, tt.wantState, tt.wantPID)
				}
				if got.ErrorMessage != tt.wantErrMsg {
					t.Fatalf("error_message = %q, want %q (rejection must not write)", got.ErrorMessage, tt.wantErrMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("UpdatePipelineRunState(%d, %q): %v", rowID, tt.to, err)
			}

			got, err := db.GetRunByRunID("dddd0001")
			if err != nil {
				t.Fatalf("reload run: %v", err)
			}
			if got.State != tt.wantState {
				t.Fatalf("state = %q, want %q", got.State, tt.wantState)
			}
			if got.PID != tt.wantPID {
				t.Fatalf("pid = %d, want %d (terminal states zero the pid)", got.PID, tt.wantPID)
			}
			if tt.wantSuccAt != (got.SuccessAt != nil) {
				t.Fatalf("success_at set = %v, want %v", got.SuccessAt != nil, tt.wantSuccAt)
			}
			if tt.wantErroAt != (got.ErroredAt != nil) {
				t.Fatalf("errored_at set = %v, want %v", got.ErroredAt != nil, tt.wantErroAt)
			}
			if got.ErrorMessage != tt.wantErrMsg {
				t.Fatalf("error_message = %q, want %q", got.ErrorMessage, tt.wantErrMsg)
			}
			for _, ts := range []*time.Time{got.SuccessAt, got.ErroredAt} {
				if ts != nil && ts.Before(base) {
					t.Fatalf("terminal timestamp %v predates the run's creation %v", ts, base)
				}
			}
		})
	}

	t.Run("missing row is ErrNotFound", func(t *testing.T) {
		db := openAt(t, ":memory:", nil)
		err := db.UpdatePipelineRunState(424242, RunSuccessful)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("error = %v, want ErrNotFound", err)
		}
	})
}

func TestListRunsNewestFirstAndLimit(t *testing.T) {
	for _, tt := range openStores(t) {
		t.Run(tt.name, func(t *testing.T) {
			db := tt.db
			pid, bid := seedProjectBranch(t, db, "/repos/order", "main")
			otherPID, otherBid := seedProjectBranch(t, db, "/repos/other", "main")

			seedRun(t, db, pid, bid, "eeee0001", base.Add(10*time.Second))
			seedRun(t, db, pid, bid, "eeee0002", base.Add(20*time.Second))
			seedRun(t, db, pid, bid, "eeee0003", base.Add(20*time.Second)) // same second: id DESC tiebreak
			seedRun(t, db, pid, bid, "eeee0004", base.Add(5*time.Second))
			seedRun(t, db, otherPID, otherBid, "eeee0005", base.Add(99*time.Second))

			all, err := db.ListRuns(pid, 0) // limit <= 0: unlimited
			if err != nil {
				t.Fatalf("ListRuns: %v", err)
			}
			want := []string{"eeee0003", "eeee0002", "eeee0001", "eeee0004"}
			if len(all) != len(want) {
				t.Fatalf("ListRuns returned %d runs, want %d", len(all), len(want))
			}
			for i, run := range all {
				if run.RunID != want[i] {
					t.Fatalf("ListRuns[%d] = %s, want %s (newest-first, id DESC tiebreak)", i, run.RunID, want[i])
				}
			}

			capped, err := db.ListRuns(pid, 2)
			if err != nil {
				t.Fatalf("ListRuns(limit=2): %v", err)
			}
			if len(capped) != 2 || capped[0].RunID != "eeee0003" || capped[1].RunID != "eeee0002" {
				t.Fatalf("ListRuns(limit=2) = %v, want [eeee0003 eeee0002]", runIDs(capped))
			}

			other, err := db.ListRuns(otherPID, 0)
			if err != nil {
				t.Fatalf("ListRuns(other): %v", err)
			}
			if len(other) != 1 || other[0].RunID != "eeee0005" {
				t.Fatalf("ListRuns(other) = %v, want [eeee0005]", runIDs(other))
			}
		})
	}
}

func runIDs(runs []PipelineRun) []string {
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = r.RunID
	}
	return out
}

func TestUpsertProjectIdempotent(t *testing.T) {
	for _, tt := range openStores(t) {
		t.Run(tt.name, func(t *testing.T) {
			db := tt.db
			repo := filepath.Join(t.TempDir(), "repo")

			wantID := projectIdentity(repo, "main")

			id, existed, err := db.UpsertProject(repo, "main", ProjectActive)
			if err != nil {
				t.Fatalf("first UpsertProject: %v", err)
			}
			if existed {
				t.Fatal("first upsert reported an existing project")
			}
			if id != wantID {
				t.Fatalf("project id = %s, want md5 hex %s", id, wantID)
			}

			id2, existed, err := db.UpsertProject(repo, "main", ProjectPinned)
			if err != nil {
				t.Fatalf("second UpsertProject: %v", err)
			}
			if !existed {
				t.Fatal("second upsert did not detect the existing project")
			}
			if id2 != id {
				t.Fatalf("project id changed across upserts: %s != %s", id2, id)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM projects`); got != 1 {
				t.Fatalf("projects rows = %d, want 1 (upsert must not duplicate)", got)
			}

			p, err := db.GetProject(id)
			if err != nil {
				t.Fatalf("GetProject: %v", err)
			}
			if p.State != ProjectPinned {
				t.Fatalf("state = %q, want %q (upsert refreshes state)", p.State, ProjectPinned)
			}
			if p.Path != repo {
				t.Fatalf("path = %q, want %q", p.Path, repo)
			}
			if p.LastPing.Before(p.CreatedAt) {
				t.Fatalf("last_ping %v predates created_at %v (upsert must refresh ping)", p.LastPing, p.CreatedAt)
			}

			// A relative spelling of the same repo lands on the same row.
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatalf("Getwd: %v", err)
			}
			rel, err := filepath.Rel(cwd, repo)
			if err != nil {
				t.Fatalf("Rel: %v", err)
			}
			if _, _, err := db.UpsertProject(rel, "main", ProjectActive); err != nil {
				t.Fatalf("UpsertProject(%q): %v", rel, err)
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM projects`); got != 1 {
				t.Fatalf("projects rows = %d, want 1 (relative spelling must dedupe)", got)
			}

			if _, _, err := db.UpsertProject(repo, "main", "chaotic"); err == nil {
				t.Fatal("UpsertProject with a state outside the CHECK list must fail")
			}
			if _, err := db.GetProject("ghost"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("GetProject(ghost) = %v, want ErrNotFound", err)
			}
			// Same derivation as the registration: the derived id resolves.
			derived, err := ProjectID(repo, "main")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.GetProject(derived); err != nil {
				t.Fatalf("GetProject(derived): %v", err)
			}
		})
	}
}

func TestUpsertBranchIdempotent(t *testing.T) {
	for _, tt := range openStores(t) {
		t.Run(tt.name, func(t *testing.T) {
			db := tt.db
			pid, _, err := db.UpsertProject("/repos/branches", "main", ProjectActive)
			if err != nil {
				t.Fatalf("UpsertProject: %v", err)
			}

			first, err := db.UpsertBranch(pid, "feature")
			if err != nil {
				t.Fatalf("first UpsertBranch: %v", err)
			}
			if first.ID <= 0 {
				t.Fatalf("branch id = %d, want > 0", first.ID)
			}
			if !first.LastSeenAt.Equal(first.CreatedAt) {
				t.Fatalf("fresh branch last_seen_at %v != created_at %v", first.LastSeenAt, first.CreatedAt)
			}

			// Simulate an old sighting, then re-upsert: id stays, ping refreshes.
			if _, err := db.Exec(`UPDATE branches SET last_seen_at = 100 WHERE id = ?`, first.ID); err != nil {
				t.Fatalf("age branch: %v", err)
			}
			second, err := db.UpsertBranch(pid, "feature")
			if err != nil {
				t.Fatalf("second UpsertBranch: %v", err)
			}
			if second.ID != first.ID {
				t.Fatalf("branch id changed across upserts: %d != %d", second.ID, first.ID)
			}
			if second.LastSeenAt.Unix() <= 100 {
				t.Fatalf("last_seen_at = %d, want refreshed past 100", second.LastSeenAt.Unix())
			}
			if got := mustCount(t, db, `SELECT COUNT(*) FROM branches`); got != 1 {
				t.Fatalf("branches rows = %d, want 1 (upsert must not duplicate)", got)
			}

			got, err := db.GetBranch(pid, "feature")
			if err != nil {
				t.Fatalf("GetBranch: %v", err)
			}
			if got.ID != first.ID {
				t.Fatalf("GetBranch id = %d, want %d", got.ID, first.ID)
			}
			if _, err := db.GetBranch(pid, "nope"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("GetBranch(nope) = %v, want ErrNotFound", err)
			}
			if _, err := db.UpsertBranch("ghost", "main"); err == nil {
				t.Fatal("UpsertBranch for an unknown project must violate the foreign key")
			}
		})
	}
}

func TestProjectTouchAndState(t *testing.T) {
	db := openAt(t, ":memory:", nil)

	p1, _, err := db.UpsertProject("/repos/a", "main", ProjectActive)
	if err != nil {
		t.Fatalf("UpsertProject a: %v", err)
	}
	p2, _, err := db.UpsertProject("/repos/b", "main", ProjectPinned)
	if err != nil {
		t.Fatalf("UpsertProject b: %v", err)
	}

	if err := db.TouchProject(p1, base); err != nil {
		t.Fatalf("TouchProject: %v", err)
	}
	got, err := db.GetProject(p1)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if !got.LastPing.Equal(base) {
		t.Fatalf("last_ping = %v, want %v", got.LastPing, base)
	}
	if err := db.TouchProject("ghost", base); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TouchProject(ghost) = %v, want ErrNotFound", err)
	}

	states := map[string]string{"stale": ProjectStale, "pinned": ProjectPinned, "active": ProjectActive}
	for want, arg := range states {
		if err := db.SetProjectState(p1, arg); err != nil {
			t.Fatalf("SetProjectState(%s): %v", arg, err)
		}
		got, err := db.GetProject(p1)
		if err != nil {
			t.Fatalf("GetProject: %v", err)
		}
		if got.State != want {
			t.Fatalf("state = %q, want %q", got.State, want)
		}
	}
	if err := db.SetProjectState("ghost", ProjectActive); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetProjectState(ghost) = %v, want ErrNotFound", err)
	}

	projects, err := db.ListProjects()
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(projects) != 2 {
		t.Fatalf("ListProjects = %d rows, want 2", len(projects))
	}
	seen := map[string]bool{}
	for _, p := range projects {
		seen[p.ID] = true
	}
	if !seen[p1] || !seen[p2] {
		t.Fatalf("ListProjects missing a seeded project: %v", seen)
	}
}

func TestCreateRunDefaultsAndRoundTrip(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/runs", "main")

	rowID, err := db.CreatePipelineRun(PipelineRun{
		RunID:     "ffff0001",
		ProjectID: pid,
		BranchID:  bid,
		StartedAt: &base,
		PID:       4242,
		DiffHash:  "cafe",
		BaseRef:   "origin/main",
	})
	if err != nil {
		t.Fatalf("CreatePipelineRun: %v", err)
	}
	if rowID <= 0 {
		t.Fatalf("row id = %d, want > 0", rowID)
	}

	got, err := db.GetRunByRunID("ffff0001")
	if err != nil {
		t.Fatalf("GetRunByRunID: %v", err)
	}
	if got.ID != rowID {
		t.Fatalf("run id = %d, want %d", got.ID, rowID)
	}
	if got.State != RunRunning {
		t.Fatalf("default state = %q, want %q", got.State, RunRunning)
	}
	if got.PID != 4242 || got.DiffHash != "cafe" || got.BaseRef != "origin/main" {
		t.Fatalf("scalars lost: %+v", got)
	}
	if got.StartedAt == nil || !got.StartedAt.Equal(base) {
		t.Fatalf("started_at = %v, want %v", got.StartedAt, base)
	}
	if got.ErroredAt != nil || got.SuccessAt != nil {
		t.Fatalf("terminal timestamps set on a fresh run: %v %v", got.ErroredAt, got.SuccessAt)
	}
	if got.ErrorMessage != "" || got.RawOutput != "" {
		t.Fatalf("text defaults lost: %+v", got)
	}
	if string(got.Passes) != "[]" {
		t.Fatalf("default passes = %q, want []", got.Passes)
	}
	if _, err := db.GetRunByRunID("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRunByRunID(missing) = %v, want ErrNotFound", err)
	}

	// Passes round-trip as layergen-shaped JSON.
	want := []PassState{{
		Name: "describe", Status: "failed", Harness: "agy", Model: "glm",
		Attempt: 2, DurationMs: 1500, Error: "exit status 1",
	}}
	passes, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal passes: %v", err)
	}
	if err := db.SetPipelinePasses(rowID, passes); err != nil {
		t.Fatalf("SetPipelinePasses: %v", err)
	}
	got, err = db.GetRunByRunID("ffff0001")
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	var gotPasses []PassState
	if err := json.Unmarshal(got.Passes, &gotPasses); err != nil {
		t.Fatalf("unmarshal stored passes: %v", err)
	}
	if fmt.Sprint(gotPasses) != fmt.Sprint(want) {
		t.Fatalf("stored passes = %v, want %v", gotPasses, want)
	}

	if err := db.SetPipelinePasses(rowID, nil); err != nil {
		t.Fatalf("SetPipelinePasses(nil): %v", err)
	}
	if err := db.SetPipelinePasses(rowID, json.RawMessage(`{invalid`)); err == nil {
		t.Fatal("SetPipelinePasses must reject non-JSON input")
	}
	if err := db.SetPipelinePasses(424242, json.RawMessage(`[]`)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetPipelinePasses(missing) = %v, want ErrNotFound", err)
	}

	// Output capture appends and stays bounded to the trailing bytes.
	if err := db.AppendPipelineOutput(rowID, "abc"); err != nil {
		t.Fatalf("AppendPipelineOutput: %v", err)
	}
	if err := db.AppendPipelineOutput(rowID, "def"); err != nil {
		t.Fatalf("AppendPipelineOutput: %v", err)
	}
	filler := strings.Repeat("x", MaxRawOutputBytes)
	if err := db.AppendPipelineOutput(rowID, filler); err != nil {
		t.Fatalf("AppendPipelineOutput(filler): %v", err)
	}
	if err := db.AppendPipelineOutput(rowID, "END"); err != nil {
		t.Fatalf("AppendPipelineOutput(END): %v", err)
	}
	got, err = db.GetRunByRunID("ffff0001")
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	wantOutput := strings.Repeat("x", MaxRawOutputBytes-3) + "END"
	if got.RawOutput != wantOutput {
		t.Fatalf("raw_output len = %d, want %d with trailing END (bounded tail)", len(got.RawOutput), len(wantOutput))
	}

	// The live pid is zeroed and success_at stamped on the legal transition.
	if err := db.UpdatePipelineRunState(rowID, RunSuccessful); err != nil {
		t.Fatalf("UpdatePipelineRunState(running→successful): %v", err)
	}
	got, err = db.GetRunByRunID("ffff0001")
	if err != nil {
		t.Fatalf("reload run: %v", err)
	}
	if got.State != RunSuccessful || got.PID != 0 || got.SuccessAt == nil {
		t.Fatalf("successful run = %+v, want state successful, pid 0, success_at set", got)
	}
	if !errors.Is(db.UpdatePipelineRunState(rowID, RunErrored), ErrInvalidTransition) {
		t.Fatal("successful run must not transition again")
	}
}

// TestTransitionFromLiveSQLite drives a temp-file store through the public
// API only — output capture, then running → errored — exactly as the
// harness adapter will.
func TestTransitionFromLiveSQLite(t *testing.T) {
	db := openFile(t, nil)
	pid, bid := seedProjectBranch(t, db, "/repos/live", "main")
	rowID := seedRun(t, db, pid, bid, "aaaa0002", base)

	if err := db.AppendPipelineOutput(rowID, "harness stderr line\n"); err != nil {
		t.Fatalf("AppendPipelineOutput: %v", err)
	}
	if err := db.UpdatePipelineRunState(rowID, RunErrored, WithErrorMessage("harness exited 3")); err != nil {
		t.Fatalf("UpdatePipelineRunState: %v", err)
	}

	got, err := db.GetRunByRunID("aaaa0002")
	if err != nil {
		t.Fatalf("GetRunByRunID: %v", err)
	}
	if got.State != RunErrored || got.ErrorMessage != "harness exited 3" || got.PID != 0 {
		t.Fatalf("errored run = %+v", got)
	}
	if got.ErroredAt == nil || !strings.HasSuffix(got.RawOutput, "stderr line\n") {
		t.Fatalf("errored run output/timestamp wrong: %+v", got)
	}
	if !errors.Is(db.UpdatePipelineRunState(rowID, RunSuccessful), ErrInvalidTransition) {
		t.Fatal("errored run must not transition again")
	}
}
