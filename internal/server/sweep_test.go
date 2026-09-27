package server

// Branch sweep tests: a server boot (or the CLI sweep) deletes branches
// whose ref is gone from their repo — cascading runs, sessions,
// diagrams, explanations and events — while the project row and the
// comment history survive. Comment rows detach (session_id/branch_id go
// NULL) keeping their branch_name snapshot, which is what these tests
// pin down.

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/store"
)

// makeSweepRepo builds a deterministic fixture repo whose default branch
// is main. Tests may run git init; the app never does.
func makeSweepRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "git", "init", "-q", "-b", "main")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	run(t, dir, "git", "config", "user.name", "Test User")
	run(t, dir, "git", "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	run(t, dir, "git", "add", "main.go")
	run(t, dir, "git", "commit", "-q", "-m", "initial")
	return dir
}

// sweepSeed is the full cascade surface one branch owns in the store.
type sweepSeed struct {
	projectID string
	branchID  int64
	runRowID  int64
	sessionID string
	commentID string
}

// seedSweepBranch creates the branch row plus one run, session, comment,
// explanation, explanation request, diagram, and review event anchored to
// it — everything a branch delete must cascade (or detach) away.
func seedSweepBranch(t *testing.T, db *store.DB, projectPath, name string) sweepSeed {
	t.Helper()
	pid, _, err := db.UpsertProject(projectPath, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project %s: %v", projectPath, err)
	}
	branch, err := db.UpsertBranch(pid, name)
	if err != nil {
		t.Fatalf("upsert branch %s: %v", name, err)
	}
	runRow, err := db.CreatePipelineRun(store.PipelineRun{
		RunID: "sweep-run-" + name, ProjectID: pid, BranchID: branch.ID, State: store.RunSuccessful,
	})
	if err != nil {
		t.Fatalf("create run for %s: %v", name, err)
	}
	session, err := db.CreateSession(store.Session{
		ID: "sweep-session-" + name, ProjectID: pid, BranchID: branch.ID, Mode: "working",
	})
	if err != nil {
		t.Fatalf("create session for %s: %v", name, err)
	}
	comment, err := db.AddComment(store.Comment{
		ID: "sweep-comment-" + name, SessionID: session.ID, BranchID: branch.ID,
		BranchName: name, ProjectID: pid, FilePath: "main.go", StartLine: 1, EndLine: 2,
		Body: "feedback on " + name, Source: store.CommentSourceHuman,
	})
	if err != nil {
		t.Fatalf("add comment for %s: %v", name, err)
	}
	// Explanations, requests, diagrams and events have no seed helpers the
	// sweep depends on; raw inserts keep the cascade surface explicit.
	if _, err := db.Exec(`INSERT INTO explanations (id, session_id, file_name, from_line, to_line, body)
		VALUES (?, ?, 'main.go', 1, 2, ?)`, "sweep-expl-"+name, session.ID, "explain "+name); err != nil {
		t.Fatalf("insert explanation for %s: %v", name, err)
	}
	if _, err := db.Exec(`INSERT INTO explanation_requests (id, session_id, file_name, from_line, to_line)
		VALUES (?, ?, 'main.go', 3, 4)`, "sweep-req-"+name, session.ID); err != nil {
		t.Fatalf("insert explanation request for %s: %v", name, err)
	}
	if _, err := db.Exec(`INSERT INTO diagrams (pipeline_run_id, layer_id, title)
		VALUES (?, 1, ?)`, runRow, "flow "+name); err != nil {
		t.Fatalf("insert diagram for %s: %v", name, err)
	}
	if _, err := db.Exec(`INSERT INTO events (type, project_id, session_id, payload)
		VALUES ('review_submitted', ?, ?, '{}')`, pid, session.ID); err != nil {
		t.Fatalf("insert event for %s: %v", name, err)
	}
	return sweepSeed{projectID: pid, branchID: branch.ID, runRowID: runRow, sessionID: session.ID, commentID: comment.ID}
}

// sweepCount runs one scalar count query.
func sweepCount(t *testing.T, db *store.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// captureStderr swaps os.Stderr for a pipe around fn and returns whatever
// was written (the boot hooks log to stderr like recoverOrphanRuns). The
// swaps take stderrMu — the same lock stderrWriter.Write holds — so a log
// line from a goroutine finishing out-of-band can never race the reroute.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stderr
	stderrMu.Lock()
	os.Stderr = w
	stderrMu.Unlock()
	read := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		read <- string(data)
	}()
	defer func() {
		stderrMu.Lock()
		os.Stderr = orig
		stderrMu.Unlock()
		w.Close()
		r.Close()
	}()
	fn()
	// Close the write end before draining, or ReadAll never returns.
	stderrMu.Lock()
	os.Stderr = orig
	stderrMu.Unlock()
	w.Close()
	return <-read
}

func mustWebStatic(t *testing.T) fs.FS {
	t.Helper()
	static, err := webStaticFS()
	if err != nil {
		t.Fatalf("web static fs: %v", err)
	}
	return static
}

// commentAnchors reads a comment row's session/branch anchors and its
// branch_name snapshot.
func commentAnchors(t *testing.T, db *store.DB, id string) (sessionID string, branchID int64, branchName string) {
	t.Helper()
	var sid sql.NullString
	var bid sql.NullInt64
	if err := db.QueryRow(`SELECT session_id, branch_id, branch_name FROM comments WHERE id = ?`, id).
		Scan(&sid, &bid, &branchName); err != nil {
		t.Fatalf("load comment %s: %v", id, err)
	}
	if sid.Valid {
		sessionID = sid.String
	}
	if bid.Valid {
		branchID = bid.Int64
	}
	return sessionID, branchID, branchName
}

// The acceptance flow: register a project with branch data, delete the
// branch ref in the fixture repo, boot a fresh server on the same
// database — the branch row (with its runs, sessions, diagrams, events)
// is swept, the comment detaches and survives with its branch_name
// snapshot, the project row stays, and the boot log names the sweep.
func TestBootSweepDeletesGoneBranchKeepsComments(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	app := newTestServer(t, repo, WithDBPath(dbPath))
	db := app.store.db
	feature := seedSweepBranch(t, db, repo, "feature")
	keeper := seedSweepBranch(t, db, repo, "keeper")
	if feature.projectID != keeper.projectID {
		t.Fatal("expected both seeds to share the project row")
	}
	run(t, repo, "git", "branch", "feature")
	run(t, repo, "git", "branch", "keeper")
	if err := app.Close(); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	// Merge-and-delete season ends: the feature ref disappears.
	run(t, repo, "git", "branch", "-D", "feature")

	var reopened *Server
	stderr := captureStderr(t, func() {
		reopened = newTestServer(t, repo, WithDBPath(dbPath))
	})
	t.Cleanup(func() { reopened.Close() })

	wantLog := fmt.Sprintf("swept %s feature: 1 runs, 1 sessions, 1 comments kept", repo)
	if !strings.Contains(stderr, wantLog) {
		t.Fatalf("expected boot log %q, got stderr:\n%s", wantLog, stderr)
	}
	if strings.Contains(stderr, "keeper") {
		t.Fatalf("keeper must not be swept, got stderr:\n%s", stderr)
	}

	boot := reopened.store.db
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM branches WHERE name = 'feature'`); got != 0 {
		t.Fatalf("feature branch row survived the boot sweep: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM branches WHERE name = 'keeper'`); got != 1 {
		t.Fatalf("keeper branch row must survive: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM pipeline_runs WHERE run_id = 'sweep-run-feature'`); got != 0 {
		t.Fatalf("feature run row survived: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM diagrams WHERE title = 'flow feature'`); got != 0 {
		t.Fatalf("feature diagram survived: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM sessions WHERE id = 'sweep-session-feature'`); got != 0 {
		t.Fatalf("feature session survived: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM explanations WHERE id = 'sweep-expl-feature'`); got != 0 {
		t.Fatalf("feature explanation survived: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM explanation_requests WHERE id = 'sweep-req-feature'`); got != 0 {
		t.Fatalf("feature explanation request survived: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM events WHERE session_id = 'sweep-session-feature'`); got != 0 {
		t.Fatalf("feature event survived: %d", got)
	}
	// The keeper keeps its whole cascade surface.
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM pipeline_runs WHERE run_id = 'sweep-run-keeper'`); got != 1 {
		t.Fatalf("keeper run row must survive: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM sessions WHERE id = 'sweep-session-keeper'`); got != 1 {
		t.Fatalf("keeper session must survive: %d", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM events WHERE session_id = 'sweep-session-keeper'`); got != 1 {
		t.Fatalf("keeper event must survive: %d", got)
	}
	// The project row always stays.
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM projects WHERE path = ?`, repo); got != 1 {
		t.Fatalf("project row must survive the sweep: %d", got)
	}
	// Comments survive: the swept branch's comment detaches keeping its
	// branch_name snapshot; the keeper's comment keeps its anchors.
	sid, bid, name := commentAnchors(t, boot, "sweep-comment-feature")
	if sid != "" || bid != 0 || name != "feature" {
		t.Fatalf("swept comment must detach with its snapshot, got session=%q branch=%d name=%q", sid, bid, name)
	}
	sid, bid, name = commentAnchors(t, boot, "sweep-comment-keeper")
	if sid != keeper.sessionID || bid != keeper.branchID || name != "keeper" {
		t.Fatalf("keeper comment must keep its anchors, got session=%q branch=%d name=%q", sid, bid, name)
	}
}

// Present branches are untouched by the boot sweep — merged or not — and
// empty-name rows are skipped rather than swept.
func TestBootSweepKeepsPresentBranchesAndEmptyNames(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	app := newTestServer(t, repo, WithDBPath(dbPath))
	db := app.store.db
	merged := seedSweepBranch(t, db, repo, "done")
	seedSweepBranch(t, db, repo, "feature")
	// "done" points at the same commit as main (fully merged); "feature"
	// gets its own commit (unmerged).
	run(t, repo, "git", "branch", "done")
	run(t, repo, "git", "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatalf("write feature change: %v", err)
	}
	run(t, repo, "git", "add", "main.go")
	run(t, repo, "git", "commit", "-q", "-m", "feature work")
	run(t, repo, "git", "checkout", "-q", "main")
	// A nameless row: never swept.
	if _, err := db.Exec(`INSERT INTO branches (project_id, name) VALUES (?, '')`, merged.projectID); err != nil {
		t.Fatalf("insert empty-name branch: %v", err)
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	reopened := newTestServer(t, repo, WithDBPath(dbPath))
	t.Cleanup(func() { reopened.Close() })

	boot := reopened.store.db
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM branches WHERE name IN ('done', 'feature', '')`); got != 3 {
		t.Fatalf("boot sweep must keep present (merged or not) and empty-name rows, kept %d of 3", got)
	}
}

// The boot path that can observe a deleted repo directory is the embedded
// owner (NewWithStore): with the repo gone, everything is unverifiable and
// every branch row is swept while the project and comments remain.
func TestBootSweepSweepsWhenRepoDirectoryGone(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	st, err := NewStoreAtPath(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	feature := seedSweepBranch(t, st.db, repo, "feature")
	keeper := seedSweepBranch(t, st.db, repo, "keeper")
	run(t, repo, "git", "branch", "feature")
	run(t, repo, "git", "branch", "keeper")
	if err := st.db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	if err := os.RemoveAll(repo); err != nil {
		t.Fatalf("remove fixture repo: %v", err)
	}

	var booted *Server
	stderr := captureStderr(t, func() {
		st2, err := NewStoreAtPath(dbPath)
		if err != nil {
			t.Fatalf("reopen store: %v", err)
		}
		booted = NewWithStore(st2, mustWebStatic(t))
	})
	if !strings.Contains(stderr, fmt.Sprintf("swept %s feature:", repo)) ||
		!strings.Contains(stderr, fmt.Sprintf("swept %s keeper:", repo)) {
		t.Fatalf("expected both branches swept in the boot log, got stderr:\n%s", stderr)
	}

	boot := booted.store.db
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM branches WHERE project_id = ?`, feature.projectID); got != 0 {
		t.Fatalf("all branch rows of a deleted repo must be swept, %d left", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM sessions WHERE project_id = ?`, feature.projectID); got != 0 {
		t.Fatalf("sessions of a deleted repo must cascade, %d left", got)
	}
	if got := sweepCount(t, boot, `SELECT COUNT(*) FROM projects WHERE path = ?`, repo); got != 1 {
		t.Fatalf("project row must survive a deleted repo: %d", got)
	}
	for _, id := range []string{feature.commentID, keeper.commentID} {
		sid, bid, name := commentAnchors(t, boot, id)
		if sid != "" || bid != 0 || name == "" {
			t.Fatalf("comment %s must survive detached with its snapshot, got session=%q branch=%d name=%q", id, sid, bid, name)
		}
	}
	if err := boot.Close(); err != nil {
		t.Fatalf("close booted store: %v", err)
	}
}

// SweepBranches semantics: the dry run reports candidates and deletes
// nothing; live sweeps gone refs; --merged adds merged-but-present
// branches; the unmerged present branch is always kept.
func TestSweepBranchesDryRunLiveAndMerged(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "sweep.db")

	st, err := NewStoreAtPath(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.db.Close() })
	db := st.db
	merged := seedSweepBranch(t, db, repo, "done")
	feature := seedSweepBranch(t, db, repo, "feature")
	gone := seedSweepBranch(t, db, repo, "gone")
	run(t, repo, "git", "branch", "done")
	run(t, repo, "git", "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatalf("write feature change: %v", err)
	}
	run(t, repo, "git", "add", "main.go")
	run(t, repo, "git", "commit", "-q", "-m", "feature work")
	run(t, repo, "git", "checkout", "-q", "main")
	run(t, repo, "git", "branch", "gone")
	run(t, repo, "git", "branch", "-D", "gone")

	// Dry run: only the gone ref is a candidate without --merged, and
	// nothing is deleted.
	res, err := SweepBranches(db, SweepOptions{})
	if err != nil {
		t.Fatalf("dry sweep: %v", err)
	}
	if len(res) != 1 || res[0].Branch != "gone" || res[0].ProjectPath != repo {
		t.Fatalf("dry run candidates = %#v, want only gone at %s", res, repo)
	}
	if res[0].Runs != 1 || res[0].Sessions != 1 || res[0].CommentsKept != 1 {
		t.Fatalf("dry run counts = %+v, want 1/1/1", res[0])
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM branches WHERE name IN ('done', 'feature', 'gone')`); got != 3 {
		t.Fatalf("dry run deleted rows: %d of 3 remain", got)
	}

	// Live without --merged: gone goes, merged-but-present done stays.
	res, err = SweepBranches(db, SweepOptions{Live: true})
	if err != nil {
		t.Fatalf("live sweep: %v", err)
	}
	if len(res) != 1 || res[0].Branch != "gone" {
		t.Fatalf("live sweep swept %#v, want only gone", res)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM branches WHERE name = 'gone'`); got != 0 {
		t.Fatalf("gone branch row must be deleted: %d left", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM branches WHERE name = 'done'`); got != 1 {
		t.Fatalf("merged-but-present branch must stay without --merged: %d rows", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM sessions WHERE id = 'sweep-session-gone'`); got != 0 {
		t.Fatalf("gone session must cascade: %d left", got)
	}
	if sid, bid, name := commentAnchors(t, db, gone.commentID); sid != "" || bid != 0 || name != "gone" {
		t.Fatalf("gone comment must detach with its snapshot, got session=%q branch=%d name=%q", sid, bid, name)
	}

	// Live with --merged: done goes, the unmerged feature stays.
	res, err = SweepBranches(db, SweepOptions{Live: true, IncludeMerged: true})
	if err != nil {
		t.Fatalf("merged live sweep: %v", err)
	}
	if len(res) != 1 || res[0].Branch != "done" {
		t.Fatalf("merged live sweep swept %#v, want only done", res)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM branches WHERE name IN ('done', 'feature')`); got != 1 {
		t.Fatalf("want only the unmerged feature branch left, %d remain", got)
	}
	if got := sweepCount(t, db, `SELECT COUNT(*) FROM comments WHERE id = ?`, merged.commentID); got != 1 {
		t.Fatalf("merged branch comment must survive: %d", got)
	}

	// Idempotent: nothing left to sweep.
	res, err = SweepBranches(db, SweepOptions{Live: true, IncludeMerged: true})
	if err != nil {
		t.Fatalf("second merged sweep: %v", err)
	}
	if len(res) != 0 {
		t.Fatalf("second merged sweep swept %#v, want none", res)
	}
	if _, bid, _ := commentAnchors(t, db, feature.commentID); bid != feature.branchID {
		t.Fatalf("feature comment must stay anchored to branch %d", feature.branchID)
	}
}

// The sweep survives a comment anchored only to the branch (no session):
// it detaches exactly like session-anchored ones.
func TestSweepBranchesDetachesBranchOnlyComments(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "sweep.db")

	st, err := NewStoreAtPath(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.db.Close() })
	db := st.db
	seed := seedSweepBranch(t, db, repo, "feature")
	if _, err := db.AddComment(store.Comment{
		ID: "branch-only-comment", BranchID: seed.branchID, BranchName: "feature",
		ProjectID: seed.projectID, FilePath: "main.go", StartLine: 5, EndLine: 5,
		Body: "anchored to the branch alone", Source: store.CommentSourceHuman,
	}); err != nil {
		t.Fatalf("add branch-only comment: %v", err)
	}
	if _, err := db.Exec(`UPDATE comments SET session_id = NULL WHERE id = 'branch-only-comment'`); err != nil {
		t.Fatalf("detach session anchor: %v", err)
	}
	run(t, repo, "git", "branch", "feature")
	run(t, repo, "git", "branch", "-D", "feature")

	res, err := SweepBranches(db, SweepOptions{Live: true})
	if err != nil {
		t.Fatalf("live sweep: %v", err)
	}
	if len(res) != 1 || res[0].Branch != "feature" {
		t.Fatalf("swept %#v, want feature", res)
	}
	sid, bid, name := commentAnchors(t, db, "branch-only-comment")
	if sid != "" || bid != 0 || name != "feature" {
		t.Fatalf("branch-only comment must survive detached, got session=%q branch=%d name=%q", sid, bid, name)
	}
}

// guard: the git plumbing the sweep relies on behaves as probed
// (rev-parse --verify --quiet exits non-zero for a missing ref, and
// branch --merged lists the merged branch without its worktree mark).
func TestSweepGitProbes(t *testing.T) {
	repo := makeSweepRepo(t)
	run(t, repo, "git", "branch", "topic")

	ctx := context.Background()
	if !branchRefExists(ctx, repo, "main") || !branchRefExists(ctx, repo, "topic") {
		t.Fatal("existing refs must resolve")
	}
	if branchRefExists(ctx, repo, "deleted") {
		t.Fatal("missing ref must not resolve")
	}
	if branchRefExists(ctx, filepath.Join(repo, "no-such-repo"), "main") {
		t.Fatal("a missing repo directory must not resolve")
	}
	if !branchMerged(ctx, repo, "main") {
		t.Fatal("the base branch itself is merged")
	}
	// topic is at the same commit as main: fully merged, and its output
	// line carries no worktree mark because it is not checked out.
	if !branchMerged(ctx, repo, "topic") {
		t.Fatal("a branch at the base commit is merged")
	}
	run(t, repo, "git", "checkout", "-q", "-b", "feature")
	run(t, repo, "git", "commit", "-q", "--allow-empty", "-m", "diverge")
	run(t, repo, "git", "checkout", "-q", "main")
	if branchMerged(ctx, repo, "feature") {
		t.Fatal("a branch with its own commits is not merged")
	}
}
