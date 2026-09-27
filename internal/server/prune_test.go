package server

// Pipeline run retention tests: the newest Keep runs per project and every
// run within the age window survive a prune; everything else is deleted
// with its summaries and diagrams cascading away, while comment history
// survives detached. Also covers the terminal-write triggers (finish /
// skipped run) and the durable raw_output bound.

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// seedPruneProject creates a project + branch pair for retention tests.
// The path needs no backing directory: pruning never probes the repo.
func seedPruneProject(t *testing.T, db *store.DB, path string) (string, int64) {
	t.Helper()
	pid, _, err := db.UpsertProject(path, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project %s: %v", path, err)
	}
	branch, err := db.UpsertBranch(pid, "main")
	if err != nil {
		t.Fatalf("upsert branch: %v", err)
	}
	return pid, branch.ID
}

// seedRunAt inserts one terminal run row created at the given time and
// returns its row id. States are terminal so boot repairs leave them alone.
func seedRunAt(t *testing.T, db *store.DB, projectID string, branchID int64, runID string, createdAt time.Time) int64 {
	t.Helper()
	id, err := db.CreatePipelineRun(store.PipelineRun{
		RunID:     runID,
		ProjectID: projectID,
		BranchID:  branchID,
		State:     store.RunSuccessful,
		CreatedAt: createdAt,
	})
	if err != nil {
		t.Fatalf("create run %s: %v", runID, err)
	}
	return id
}

// seedRunsAt inserts n runs for one project, oldest first: run i is created
// i*24h before base (i = 0 is the oldest).
func seedRunsAt(t *testing.T, db *store.DB, projectID string, branchID int64, prefix string, n int, oldest time.Time) []int64 {
	t.Helper()
	ids := make([]int64, n)
	for i := 0; i < n; i++ {
		ids[i] = seedRunAt(t, db, projectID, branchID, fmt.Sprintf("%s-%02d", prefix, i), oldest.Add(time.Duration(i)*24*time.Hour))
	}
	return ids
}

func runIDsOf(t *testing.T, db *store.DB, projectID string) []string {
	t.Helper()
	runs, err := db.ListRuns(projectID, 0)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	out := make([]string, len(runs))
	for i, r := range runs {
		out[i] = r.RunID
	}
	return out
}

// daysAgo is a created_at helper: n calendar days before now (UTC).
func daysAgo(now time.Time, n int) time.Time {
	return now.UTC().AddDate(0, 0, -n)
}

// The retention rule itself: a run survives when it is among the newest 20
// of its project OR created within the last 30 days. Dry runs count without
// deleting; live deletes exactly the reported rows.
func TestPrunePipelineRunsRetention(t *testing.T) {
	tests := []struct {
		name      string
		ages      []int // days old, oldest first
		wantPrune int64
		wantKeep  int64
	}{
		{
			name:      "twenty five old runs keep newest twenty",
			ages:      []int{100, 99, 98, 97, 96, 95, 94, 93, 92, 91, 90, 89, 88, 87, 86, 85, 84, 83, 82, 81, 80, 79, 78, 77, 76},
			wantPrune: 5,
			wantKeep:  20,
		},
		{
			name:      "recent runs survive beyond the newest twenty",
			ages:      []int{29, 28, 27, 26, 25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 13, 12, 11, 10, 9, 8, 7, 6, 5},
			wantPrune: 0,
			wantKeep:  25,
		},
		{
			name:      "old runs beyond the newest twenty go",
			ages:      []int{60, 59, 58, 57, 56, 55, 54, 53, 52, 51, 50, 49, 48, 47, 46, 45, 44, 43, 42, 41, 29, 28, 27, 26, 25, 24, 23, 22, 21, 20},
			wantPrune: 10,
			wantKeep:  20,
		},
		{
			name:      "run exactly at the age window edge stays",
			ages:      []int{31, 30},
			wantPrune: 0,
			wantKeep:  2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, live := range []bool{false, true} {
				t.Run(fmt.Sprintf("live=%v", live), func(t *testing.T) {
					runRetentionCase(t, tt.ages, tt.wantPrune, tt.wantKeep, live)
				})
			}
		})
	}
}

// runRetentionCase seeds one project with runs of the given ages and checks
// one PrunePipelineRuns pass (live or dry) against the expected counts.
func runRetentionCase(t *testing.T, ages []int, wantPrune, wantKeep int64, live bool) {
	t.Helper()
	now := time.Now().UTC()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	pid, branch := seedPruneProject(t, db, fmt.Sprintf("/repos/prune-live-%v", live))
	for i, age := range ages {
		seedRunAt(t, db, pid, branch, fmt.Sprintf("run-%02d", i), daysAgo(now, age))
	}

	results, err := PrunePipelineRuns(db, PruneOptions{Live: live, Policy: DefaultRetentionPolicy(), Now: now})
	if err != nil {
		t.Fatalf("PrunePipelineRuns: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	got := results[0]
	if got.ProjectID != pid || got.Runs != int64(len(ages)) {
		t.Fatalf("result header = %+v, want project %s with %d runs", got, pid, len(ages))
	}
	if got.Pruned != wantPrune || got.Kept != wantKeep {
		t.Fatalf("live=%v pruned=%d kept=%d, want %d/%d", live, got.Pruned, got.Kept, wantPrune, wantKeep)
	}

	remaining := int64(sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, pid))
	if !live {
		if remaining != int64(len(ages)) {
			t.Fatalf("dry run deleted rows: %d remain of %d", remaining, len(ages))
		}
		return
	}
	if remaining != wantKeep {
		t.Fatalf("remaining runs = %d, want %d", remaining, wantKeep)
	}
}

// Projects are pruned independently: one project's flood of stale runs
// never costs another project its history.
func TestPrunePipelineRunsProjectsAreIndependent(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	now := time.Now().UTC()
	pidA, branchA := seedPruneProject(t, db, "/repos/flooded")
	pidB, branchB := seedPruneProject(t, db, "/repos/quiet")
	seedRunsAt(t, db, pidA, branchA, "a", 25, daysAgo(now, 100))
	seedRunsAt(t, db, pidB, branchB, "b", 3, daysAgo(now, 100))

	results, err := PrunePipelineRuns(db, PruneOptions{Live: true, Policy: DefaultRetentionPolicy(), Now: now})
	if err != nil {
		t.Fatalf("PrunePipelineRuns: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	byProject := map[string]PruneResult{}
	for _, r := range results {
		byProject[r.ProjectID] = r
	}
	if got := byProject[pidA]; got.Pruned != 5 || got.Kept != 20 {
		t.Fatalf("flooded project = %+v, want prune 5 keep 20", got)
	}
	if got := byProject[pidB]; got.Pruned != 0 || got.Kept != 3 {
		t.Fatalf("quiet project = %+v, want prune 0 keep 3", got)
	}
}

// Pruning a run cascades its summaries and diagrams away; comment history
// survives with the run link detached (pipeline_run_id NULL) and the text
// intact. The project row always stays.
func TestPruneCascadesSummariesDiagramsKeepsComments(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	now := time.Now().UTC()
	pid, branch := seedPruneProject(t, db, "/repos/cascade")
	// The doomed run is the only stale one: 24 fresh fillers all sit inside
	// the age window, so exactly the doomed run is pruned.
	doomed := seedRunAt(t, db, pid, branch, "doomed", daysAgo(now, 100))
	seedRunsAt(t, db, pid, branch, "filler", 24, daysAgo(now, 25)) // 25..2 days old

	if _, err := db.AddSummary(store.Summary{
		PipelineRunID: doomed, ProjectID: pid,
		FileName: "a.go", FromLine: 1, ToLine: 2, Text: "overview text", Kind: "overview",
	}); err != nil {
		t.Fatalf("add summary: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO diagrams (pipeline_run_id, layer_id, title) VALUES (?, 1, 'flow')`, doomed); err != nil {
		t.Fatalf("insert diagram: %v", err)
	}
	comment, err := db.AddComment(store.Comment{
		ID: "prune-comment", BranchID: branch, BranchName: "main", PipelineRunID: doomed,
		ProjectID: pid, FilePath: "a.go", StartLine: 1, EndLine: 2,
		Body: "history keeper", Source: store.CommentSourceHuman,
	})
	if err != nil {
		t.Fatalf("add comment: %v", err)
	}

	results, err := PrunePipelineRuns(db, PruneOptions{Live: true, Policy: DefaultRetentionPolicy(), Now: now})
	if err != nil {
		t.Fatalf("PrunePipelineRuns: %v", err)
	}
	if len(results) != 1 || results[0].Pruned != 1 {
		t.Fatalf("results = %+v, want exactly one pruned run", results)
	}

	if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE id = ?`, doomed); got != 0 {
		t.Fatalf("doomed run survived, %d rows", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM summaries WHERE pipeline_run_id = ?`, doomed); got != 0 {
		t.Fatalf("summaries of the pruned run must cascade, %d left", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ?`, doomed); got != 0 {
		t.Fatalf("diagrams of the pruned run must cascade, %d left", got)
	}
	survivor, err := db.GetComment(comment.ID)
	if err != nil {
		t.Fatalf("get comment: %v", err)
	}
	if survivor.PipelineRunID != 0 {
		t.Fatalf("comment run link = %d, want detached (0)", survivor.PipelineRunID)
	}
	if survivor.Body != "history keeper" || survivor.BranchName != "main" || survivor.ProjectID != pid {
		t.Fatalf("comment snapshot damaged: %+v", survivor)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM projects WHERE id = ?`, pid); got != 1 {
		t.Fatalf("project row must survive a prune: %d", got)
	}
}

// The newest-20 leg uses ListRuns' ordering (created_at DESC, id DESC), so
// with identical timestamps the later rows count as newer.
func TestPruneKeepsNewestOnTiedTimestamps(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	pid, branch := seedPruneProject(t, db, "/repos/tied")
	same := daysAgo(time.Now().UTC(), 100)
	for i := 0; i < 25; i++ {
		seedRunAt(t, db, pid, branch, fmt.Sprintf("tied-%02d", i), same)
	}
	if _, err := PrunePipelineRuns(db, PruneOptions{Live: true, Policy: DefaultRetentionPolicy(), Now: time.Now().UTC()}); err != nil {
		t.Fatalf("PrunePipelineRuns: %v", err)
	}
	kept := runIDsOf(t, db, pid)
	if len(kept) != 20 {
		t.Fatalf("kept %d runs, want 20", len(kept))
	}
	for _, gone := range []string{"tied-00", "tied-01", "tied-02", "tied-03", "tied-04"} {
		for _, id := range kept {
			if id == gone {
				t.Fatalf("oldest row %s must go on a tie, but it survived", gone)
			}
		}
	}
}

// Both terminal-write paths in the adapter (finish + skipped-run) apply the
// retention policy to the run's project.
func TestTerminalWritesTriggerPrune(t *testing.T) {
	tests := []struct {
		name    string
		finish  func(s *Server, projectID string, rowID int64, branch store.Branch)
		wantRun string // expected state of the triggering run afterwards
	}{
		{
			name: "successful finish",
			finish: func(s *Server, projectID string, rowID int64, _ store.Branch) {
				s.finishPipelineRun(projectID, rowID, nil)
			},
			wantRun: store.RunSuccessful,
		},
		{
			name: "errored finish",
			finish: func(s *Server, projectID string, rowID int64, _ store.Branch) {
				s.finishPipelineRun(projectID, rowID, errors.New("harness exploded"))
			},
			wantRun: store.RunErrored,
		},
		{
			name: "ready skip",
			finish: func(s *Server, projectID string, _ int64, branch store.Branch) {
				s.recordSkippedRun(projectID, branch, layergen.Options{BaseRef: "main"})
			},
			wantRun: store.RunReady,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := makeSweepRepo(t)
			app := newTestServer(t, repo)
			defer app.Close()
			db := app.store.db

			pid, _, err := db.UpsertProject(repo, "main", store.ProjectActive)
			if err != nil {
				t.Fatalf("upsert project: %v", err)
			}
			branch, err := db.UpsertBranch(pid, "main")
			if err != nil {
				t.Fatalf("upsert branch: %v", err)
			}
			// 25 stale runs; then the triggering write adds one fresh row
			// (the ready skip creates its own; the finishes need a running
			// row to move to terminal).
			seedRunsAt(t, db, pid, branch.ID, "stale", 25, daysAgo(time.Now().UTC(), 100))
			rowID := int64(0)
			if tt.wantRun != store.RunReady {
				rowID, err = db.CreatePipelineRun(store.PipelineRun{
					RunID: "trigger", ProjectID: pid, BranchID: branch.ID,
					State: store.RunRunning, CreatedAt: time.Now().UTC(),
				})
				if err != nil {
					t.Fatalf("create running trigger run: %v", err)
				}
			}

			tt.finish(app, pid, rowID, branch)

			if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, pid); got != 20 {
				t.Fatalf("runs after terminal write = %d, want 20 (retention applied)", got)
			}
			if tt.wantRun == store.RunReady {
				if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ? AND state = 'ready'`, pid); got != 1 {
					t.Fatalf("ready rows = %d, want 1", got)
				}
				return
			}
			row, err := db.GetRunByRunID("trigger")
			if err != nil {
				t.Fatalf("get trigger run: %v", err)
			}
			if row.State != tt.wantRun {
				t.Fatalf("trigger run state = %q, want %q", row.State, tt.wantRun)
			}
		})
	}
}

// A run whose captured output outgrows the durable bound round-trips as
// head + elision marker + tail, exactly.
func TestRawOutputBoundRoundTrips(t *testing.T) {
	repo := makeSweepRepo(t)
	app := newTestServer(t, repo)
	defer app.Close()
	db := app.store.db

	pid, _, err := db.UpsertProject(repo, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	branch, err := db.UpsertBranch(pid, "main")
	if err != nil {
		t.Fatalf("upsert branch: %v", err)
	}

	// 8 KiB + 100 KiB + 64 KiB = 172 KiB total, still under the store's
	// 1 MiB in-flight backstop, so the head the adapter captured is the
	// head that must survive.
	head := strings.Repeat("H", rawOutputHeadBytes)
	middle := strings.Repeat("m", 100<<10)
	tail := strings.Repeat("T", rawOutputTailBytes)

	rowID, err := db.CreatePipelineRun(store.PipelineRun{
		RunID: "bound-run", ProjectID: pid, BranchID: branch.ID,
		State: store.RunRunning, CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	full := ""
	for _, chunk := range []string{head, middle, tail} {
		if err := db.AppendPipelineOutput(rowID, chunk); err != nil {
			t.Fatalf("append output: %v", err)
		}
		full += chunk
	}

	app.finishPipelineRun(pid, rowID, nil)

	row, err := db.GetRunByRunID("bound-run")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	wantMarker := rawOutputElisionMarker(len(middle))
	want := head + wantMarker + tail
	if row.RawOutput != want {
		t.Fatalf("raw_output round-trip mismatch:\n got len %d\nwant len %d", len(row.RawOutput), len(want))
	}
	if !strings.Contains(row.RawOutput, "[letsreview] output elided: 102400 bytes omitted") {
		t.Fatalf("elision marker missing or wrong: %q", row.RawOutput[rawOutputHeadBytes:rawOutputHeadBytes+80])
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, pid); got != 1 {
		t.Fatalf("run must survive its own retention pass, %d left", got)
	}
}

// boundRawOutput itself: small output untouched, big output cut to the
// exact head+marker+tail shape.
func TestBoundRawOutput(t *testing.T) {
	small := "short harness output"
	if got := boundRawOutput(small); got != small {
		t.Fatalf("small output changed: %q", got)
	}
	head := strings.Repeat("A", rawOutputHeadBytes)
	tail := strings.Repeat("Z", rawOutputTailBytes)
	full := head + strings.Repeat("x", 1000) + tail
	got := boundRawOutput(full)
	if got != head+rawOutputElisionMarker(1000)+tail {
		t.Fatalf("bounded output = %q...%q, want head+marker(1000)+tail", got[:20], got[len(got)-20:])
	}
	if len(got) != rawOutputHeadBytes+len(rawOutputElisionMarker(1000))+rawOutputTailBytes {
		t.Fatalf("bounded length = %d, want head+marker+tail", len(got))
	}
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) {
		t.Fatal("bounded output must keep the exact head and tail bytes")
	}
}

// Acceptance: seed 25 runs of mixed ages, boot the server, and exactly the
// newest 20 plus any run within 30 days remain. Summaries and diagrams of a
// pruned run cascade away; its comment survives detached.
func TestBootPruneKeepsNewestAndRecent(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")
	now := time.Now().UTC()

	st, err := NewStoreAtPath(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	pid, branch := seedPruneProject(t, st.db, repo)
	// 15 old runs (the 5 oldest beyond the newest-20 window) + 10 recent.
	old := seedRunsAt(t, st.db, pid, branch, "old", 15, daysAgo(now, 100))      // 100..86 days
	recent := seedRunsAt(t, st.db, pid, branch, "recent", 10, daysAgo(now, 14)) // 14..5 days
	doomed := old[0]                                                            // 100 days old, oldest overall
	if _, err := st.db.AddSummary(store.Summary{
		PipelineRunID: doomed, ProjectID: pid, FileName: "a.go", FromLine: 1, ToLine: 2, Text: "doomed summary",
	}); err != nil {
		t.Fatalf("add summary: %v", err)
	}
	if _, err := st.db.Exec(`INSERT INTO diagrams (pipeline_run_id, layer_id, title) VALUES (?, 0, 'doomed flow')`, doomed); err != nil {
		t.Fatalf("insert diagram: %v", err)
	}
	comment, err := st.db.AddComment(store.Comment{
		ID: "boot-prune-comment", BranchID: branch, BranchName: "main", PipelineRunID: doomed,
		ProjectID: pid, FilePath: "a.go", StartLine: 1, EndLine: 2,
		Body: "survives the prune", Source: store.CommentSourceHuman,
	})
	if err != nil {
		t.Fatalf("add comment: %v", err)
	}
	if err := st.db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	app := newTestServer(t, repo, WithDBPath(dbPath))
	defer app.Close()
	db := app.store.db

	if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, pid); got != 20 {
		t.Fatalf("runs after boot = %d, want 20 (10 newest old + 10 recent)", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE id = ?`, doomed); got != 0 {
		t.Fatal("oldest run must be pruned at boot")
	}
	for _, id := range old[5:] {
		if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE id = ?`, id); got != 1 {
			t.Fatalf("run %d is inside the newest-20 window and must survive", id)
		}
	}
	for _, id := range recent {
		if got := sweepCount(t, db, `SELECT COUNT(*) FROM pipeline_runs WHERE id = ?`, id); got != 1 {
			t.Fatalf("recent run %d is within 30 days and must survive", id)
		}
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM summaries WHERE pipeline_run_id = ?`, doomed); got != 0 {
		t.Fatalf("summary of pruned run must cascade, %d left", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM diagrams WHERE pipeline_run_id = ?`, doomed); got != 0 {
		t.Fatalf("diagram of pruned run must cascade, %d left", got)
	}
	survivor, err := db.GetComment(comment.ID)
	if err != nil {
		t.Fatalf("get comment: %v", err)
	}
	if survivor.PipelineRunID != 0 || survivor.Body != "survives the prune" {
		t.Fatalf("comment must survive detached and intact: %+v", survivor)
	}
}

// With LETSREVIEW_PIPELINE_DEBUG=1 the boot prune reports the surviving run
// count and the database file size (flipping the package debug var is the
// same signal the env sets at process start).
func TestBootPruneDebugPrint(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	pid, branch := seedPruneProject(t, db, "/repos/debugprint")
	seedRunsAt(t, db, pid, branch, "d", 25, daysAgo(time.Now().UTC(), 100))

	prev := debugPipeline
	debugPipeline = true
	defer func() { debugPipeline = prev }()
	stderr := captureStderr(t, func() { pruneRunsAtBoot(db) })
	if !strings.Contains(stderr, "[pipeline-debug] boot prune: 20 pipeline run(s) across 1 project(s)") {
		t.Fatalf("debug run count line missing, got:\n%s", stderr)
	}
	if !strings.Contains(stderr, "db :memory: (") {
		t.Fatalf("debug db size missing, got:\n%s", stderr)
	}
}
