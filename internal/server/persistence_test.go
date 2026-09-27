package server

// Persistence acceptance tests: SQLite is the source of truth, so a server
// restart on the same database must bring back sessions, comments, their
// resolved state, review events, and the review history. Also covered: the
// one-time legacy import of the pre-SQLite reviews.json + findings
// artifact on first open of an empty database.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/store"
)

func TestRestartSurvivalRestoresCommentsAndReviews(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	// First serve cycle: create a session, comment, resolve it, submit.
	app := newTestServer(t, repo, WithDBPath(dbPath))
	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	fbResolved := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath": "main.go", "startLine": 1, "endLine": 2, "body": "Fix this before merge.",
	})
	fbOpen := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath": "main.go", "startLine": 3, "endLine": 3, "body": "Keep this one open.",
	})
	req := httptest.NewRequest(http.MethodPatch, scope(t, app)+"/sessions/"+session.ID+"/feedback/"+fbResolved.ID+"/resolve", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve returned %d: %s", rec.Code, rec.Body.String())
	}
	submitRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(submitRec, httptest.NewRequest(http.MethodPost, scope(t, app)+"/sessions/"+session.ID+"/submit-review", nil))
	if submitRec.Code != http.StatusOK {
		t.Fatalf("submit returned %d: %s", submitRec.Code, submitRec.Body.String())
	}
	if err := app.Close(); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	// Second serve cycle on the SAME database: everything is back.
	reopened := newTestServer(t, repo, WithDBPath(dbPath))
	sessions := getJSON[[]Session](t, reopened.Handler(), scope(t, reopened)+"/sessions")
	if len(sessions) != 1 || sessions[0].ID != session.ID {
		t.Fatalf("expected the session to survive the restart, got %#v", sessions)
	}
	if sessions[0].Title != session.Title || sessions[0].Summary != session.Summary {
		t.Fatalf("session identity changed across restart: %#v vs %#v", sessions[0], session)
	}
	// Live feedback is the human rows only: the submitted-review snapshot
	// rows (agent source) never appear as reviewer comments.
	if len(sessions[0].Feedback) != 2 {
		t.Fatalf("expected exactly the 2 human comments in the session list, got %#v", sessions[0].Feedback)
	}
	if len(sessions[0].Files) != 1 || sessions[0].Files[0].Path != "main.go" {
		t.Fatalf("expected session files re-parsed from the stored diff, got %#v", sessions[0].Files)
	}

	var resolvedBack, openBack *Feedback
	for _, fb := range sessions[0].Feedback {
		switch fb.ID {
		case fbResolved.ID:
			resolvedBack = &fb
		case fbOpen.ID:
			openBack = &fb
		}
	}
	if resolvedBack == nil || !resolvedBack.Resolved || resolvedBack.ResolvedAt == nil {
		t.Fatalf("expected resolved comment with timestamp after restart, got %#v", resolvedBack)
	}
	if openBack == nil || openBack.Resolved {
		t.Fatalf("expected the unresolved comment to stay open, got %#v", openBack)
	}

	// Agent payload and review history are rebuilt from the store.
	payload := getJSON[map[string]any](t, reopened.Handler(), scope(t, reopened)+"/sessions/"+session.ID+"/agent-payload")
	comments := payload["comments"].([]any)
	if len(comments) != 2 {
		t.Fatalf("expected both comments after restart, got %#v", comments)
	}

	records := getJSON[[]ReviewRecord](t, reopened.Handler(), scope(t, reopened)+"/reviews")
	if len(records) != 1 {
		t.Fatalf("expected 1 review record after restart, got %d", len(records))
	}
	if records[0].SessionID != session.ID || records[0].CommentCount != 1 {
		t.Fatalf("expected the unresolved-only review record, got %#v", records[0])
	}
	if records[0].Comments[0].ID != fbOpen.ID {
		t.Fatalf("expected review record to carry the open comment, got %#v", records[0].Comments)
	}

	// The event log replays from the database, not from memory.
	events := reopened.Store().GetEventsAfter(session.ID, 0)
	if len(events) != 1 || events[0].Type != "review_submitted" || events[0].Review == nil {
		t.Fatalf("expected the review event to survive the restart, got %#v", events)
	}
	if events[0].Seq == 0 {
		t.Fatal("expected a persisted sequence number")
	}
	if reopened.Store().LastEventSeq() < events[0].Seq {
		t.Fatal("expected the global sequence to cover the replayed event")
	}

	// The owning project came back with the same md5 identity.
	if got := onlyProjectIDForRepo(t, reopened, repo); got != mustProjectID(t, repo) {
		t.Fatalf("expected project id %s after restart, got %s", mustProjectID(t, repo), got)
	}

	// Branch rows: the repo's current branch was registered in both cycles.
	branches, err := reopened.store.db.Query(
		`SELECT b.name FROM branches b JOIN projects p ON p.id = b.project_id WHERE p.path = ?`, repo)
	if err != nil {
		t.Fatalf("query branches: %v", err)
	}
	defer branches.Close()
	if !branches.Next() {
		t.Fatal("expected a branch row for the restarted project")
	}
	branches.Close()
}

func TestLegacyImportOnFirstOpenOfEmptyDB(t *testing.T) {
	repo := makeRepo(t)
	dbPath := filepath.Join(t.TempDir(), "review.db")

	// The pre-SQLite on-disk history: one submitted review with two agent
	// comments (one resolved), plus a findings artifact with a summary and
	// one layer diagram.
	reviews := []ReviewRecord{{
		ID:           "legacy-1",
		SessionID:    "legacy-session-1",
		SubmittedAt:  timeAt(t, "2026-01-02T03:04:05Z"),
		BaseRef:      "main",
		Branch:       "master",
		CommentCount: 2,
		Comments: []AgentComment{
			{ID: "legacy-c1", FilePath: "main.go", StartLine: 1, EndLine: 2, Body: "Legacy fix.", CreatedAt: timeAt(t, "2026-01-02T03:00:00Z"), Resolved: true, ResolvedAt: ptrTime(timeAt(t, "2026-01-02T03:03:00Z"))},
			{ID: "legacy-c2", FilePath: "main.go", StartLine: 5, EndLine: 5, Body: "Legacy open.", CreatedAt: timeAt(t, "2026-01-02T03:01:00Z")},
		},
	}}
	legacyDir := filepath.Join(repo, ".git", "letsreview")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reviews)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "reviews.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	findings := map[string]any{
		"findings": []map[string]any{{
			"id": "f1", "severity": "major", "file": "main.go", "line": 3,
			"title": "Unchecked error", "detail": "Handle the error return.",
		}},
		"diagrams": []map[string]any{{
			"layerId": 1,
			"diagrams": []map[string]any{{
				"title":        "Request flow",
				"participants": []string{"client", "server"},
				"messages":     []map[string]any{{"from": 0, "to": 1, "label": "GET"}},
			}},
		}},
	}
	fraw, err := json.Marshal(findings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "findings-output.json"), fraw, 0o644); err != nil {
		t.Fatal(err)
	}

	app := newTestServer(t, repo, WithDBPath(dbPath), WithFindingsJSON(filepath.Join(repo, "findings-output.json")))

	// Sessions + agent comments with branch snapshots are imported.
	sessions := getJSON[[]Session](t, app.Handler(), scope(t, app)+"/sessions")
	if len(sessions) != 1 || sessions[0].ID != "legacy-session-1" {
		t.Fatalf("expected imported session, got %#v", sessions)
	}
	comments, err := app.store.db.ListCommentsByProject(onlyProjectID(t, app))
	if err != nil {
		t.Fatalf("list imported comments: %v", err)
	}
	if len(comments) != 2 {
		t.Fatalf("expected 2 imported comments, got %d", len(comments))
	}
	byID := map[string]store.Comment{}
	for _, c := range comments {
		byID[c.ID] = c
	}
	if c := byID["legacy-c1"]; c.Source != store.CommentSourceAgent || !c.Resolved || c.BranchName != "master" {
		t.Fatalf("expected resolved agent comment with branch snapshot, got %#v", c)
	}
	if c := byID["legacy-c2"]; c.Source != store.CommentSourceAgent || c.Resolved {
		t.Fatalf("expected open agent comment, got %#v", c)
	}

	// Findings became summaries; the diagram landed on the synthetic run.
	summaries, err := app.store.db.ListSummariesByProject(onlyProjectID(t, app))
	if err != nil || len(summaries) != 1 {
		t.Fatalf("expected 1 imported summary, got %d (err=%v)", len(summaries), err)
	}
	if summaries[0].FileName != "main.go" || summaries[0].Severity != store.SeverityMajor {
		t.Fatalf("expected major summary on main.go, got %#v", summaries[0])
	}
	run := newestRun(t, app)
	if run.State != store.RunReady {
		t.Fatalf("expected the synthetic import run to be ready, got %q", run.State)
	}
	diagrams, err := app.store.db.LoadLayerDiagrams(run.ID, 1)
	if err != nil || len(diagrams) != 1 {
		t.Fatalf("expected 1 imported diagram, got %d (err=%v)", len(diagrams), err)
	}
	if diagrams[0].Title != "Request flow" || len(diagrams[0].Participants) != 2 {
		t.Fatalf("expected imported diagram content, got %#v", diagrams[0])
	}

	// The import guard: reopening the same database does not duplicate rows.
	// Single-owner store: close the first server so the reopen can take
	// the database lock.
	app.Close()
	reopened := newTestServer(t, repo, WithDBPath(dbPath), WithFindingsJSON(filepath.Join(repo, "findings-output.json")))
	comments, err = reopened.store.db.ListCommentsByProject(onlyProjectID(t, reopened))
	if err != nil || len(comments) != 2 {
		t.Fatalf("expected exactly 2 comments after reopen, got %d (err=%v)", len(comments), err)
	}
	summaries, err = reopened.store.db.ListSummariesByProject(onlyProjectID(t, reopened))
	if err != nil || len(summaries) != 1 {
		t.Fatalf("expected exactly 1 summary after reopen, got %d (err=%v)", len(summaries), err)
	}
}

func TestJoiningProcessSharesServerDB(t *testing.T) {
	// The two-process flow: a second CLI process registers its repo with
	// the running server over HTTP (the server-side row is what both see).
	repoA := makeRepo(t)
	repoB := makeRepo(t)
	app := newTestServer(t, repoA)

	registered := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repoB})
	if registered.ID != mustProjectID(t, repoB) {
		t.Fatalf("expected md5 id for repo B, got %s", registered.ID)
	}
	session := postJSON[Session](t, app.Handler(), "/api/projects/"+registered.ID+"/sessions", map[string]string{"mode": "working"})
	postJSON[Feedback](t, app.Handler(), "/api/projects/"+registered.ID+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath": "main.go", "startLine": 1, "endLine": 1, "body": "From joiner.",
	})

	projects := getJSON[[]Project](t, app.Handler(), "/api/projects")
	if len(projects) != 2 {
		t.Fatalf("expected owner + joiner, got %d", len(projects))
	}
	// Heartbeat keeps the joiner alive; the DB row is touched.
	hb := httptest.NewRequest(http.MethodPost, "/api/projects/"+registered.ID+"/heartbeat", nil)
	hbRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(hbRec, hb)
	if hbRec.Code != http.StatusOK {
		t.Fatalf("heartbeat returned %d", hbRec.Code)
	}
}

// timeAt parses a fixed RFC3339 timestamp for deterministic fixtures.
func timeAt(t *testing.T, value string) time.Time {
	t.Helper()
	ts, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %s: %v", value, err)
	}
	return ts
}

func ptrTime(ts time.Time) *time.Time { return &ts }

// mustProjectID derives the identity the same way the server does.
func mustProjectID(t *testing.T, repo string) string {
	t.Helper()
	id, err := store.ProjectID(repo, gitdiff.Branch(context.Background(), repo))
	if err != nil {
		t.Fatal(err)
	}
	return id
}
