package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mohammed-io/letsreview/internal/store"
)

// addComment is the test's shorthand for the UI's add-comment call.
func addComment(t *testing.T, app *Server, path, sessionID, filePath, body string) Feedback {
	t.Helper()
	return postJSON[Feedback](t, app.Handler(), path+"/sessions/"+sessionID+"/feedback", map[string]any{
		"filePath":  filePath,
		"startLine": 1,
		"endLine":   2,
		"body":      body,
	})
}

// sendToAgent posts the UI's send-to-agent call and returns the response.
func sendToAgent(t *testing.T, app *Server, path, sessionID string, ids ...string) map[string]any {
	t.Helper()
	return postJSON[map[string]any](t, app.Handler(), path+"/sessions/"+sessionID+"/feedback/send-to-agent", map[string]any{
		"commentIds": ids,
	})
}

// TestSendToAgentGatesAndPublishesOneEvent covers the marking half of the
// loop: sent_at set on every named comment, exactly one feedback_sent
// event carrying ids plus full comment objects, and the pending queue
// serving the gated comments with a fresh staleness verdict.
func TestSendToAgentGatesAndPublishesOneEvent(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	path := scope(t, app)
	session := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})
	first := addComment(t, app, path, session.ID, "main.go", "Rename value.")
	second := addComment(t, app, path, session.ID, "main.go", "Guard the added func.")

	res := sendToAgent(t, app, path, session.ID, first.ID, second.ID)
	if res["commentCount"] != float64(2) || res["status"] != "sent" {
		t.Fatalf("expected both comments sent, got %#v", res)
	}

	// Gate state is visible on the session wire shape the UI renders.
	got := getJSON[Session](t, app.Handler(), path+"/sessions/"+session.ID)
	if len(got.Feedback) != 2 {
		t.Fatalf("expected both comments listed, got %#v", got.Feedback)
	}
	for _, fb := range got.Feedback {
		if fb.SentAt == nil {
			t.Fatalf("expected sentAt on comment %s", fb.ID)
		}
	}

	// Exactly one event for the batch, with ids and full comment objects.
	rows, err := app.store.db.ListEventsBySession(session.ID, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	var sentEvents []store.ReviewEvent
	for _, row := range rows {
		if row.Type == EventFeedbackSent {
			sentEvents = append(sentEvents, row)
		}
	}
	if len(sentEvents) != 1 {
		t.Fatalf("expected exactly 1 feedback_sent event, got %d", len(sentEvents))
	}
	var payload struct {
		CommentIDs []string `json:"commentIds"`
		Comments   []struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(sentEvents[0].Payload, &payload); err != nil {
		t.Fatalf("decode feedback_sent payload: %v", err)
	}
	if len(payload.CommentIDs) != 2 || len(payload.Comments) != 2 {
		t.Fatalf("expected 2 ids and 2 comment objects, got %#v", payload)
	}
	if payload.Comments[0].Body != "Rename value." {
		t.Fatalf("expected comment body in payload, got %#v", payload.Comments)
	}

	// The agent's queue sees both, fresh, with sentAt stamps.
	pending := getJSON[PendingFeedback](t, app.Handler(), path+"/sessions/"+session.ID+"/feedback/pending")
	if pending.Staleness != StalenessFresh {
		t.Fatalf("expected fresh staleness, got %q", pending.Staleness)
	}
	if len(pending.Comments) != 2 {
		t.Fatalf("expected 2 pending comments, got %#v", pending.Comments)
	}
	for _, c := range pending.Comments {
		if c.Status != CommentStatusFresh {
			t.Fatalf("expected fresh status on %s, got %q", c.ID, c.Status)
		}
		if c.SentAt.IsZero() || c.Body == "" {
			t.Fatalf("expected sentAt and body on pending comment, got %#v", c)
		}
	}
}

// TestPendingFeedbackGateOnlyServesSentUnresolved pins the gate: unsent
// comments are invisible, resolved comments drop out even though they were
// sent, and a later send admits the previously hidden comment.
func TestPendingFeedbackGateOnlyServesSentUnresolved(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	path := scope(t, app)
	session := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})
	sentOne := addComment(t, app, path, session.ID, "main.go", "Sent and open.")
	neverSent := addComment(t, app, path, session.ID, "main.go", "Kept private.")
	sentResolved := addComment(t, app, path, session.ID, "other.go", "Sent, then closed.")

	res := sendToAgent(t, app, path, session.ID, sentOne.ID, sentResolved.ID)
	if res["commentCount"] != float64(2) {
		t.Fatalf("expected 2 sent, got %#v", res)
	}

	pending := getJSON[PendingFeedback](t, app.Handler(), path+"/sessions/"+session.ID+"/feedback/pending")
	if len(pending.Comments) != 2 || pending.Comments[0].ID != sentOne.ID || pending.Comments[1].ID != sentResolved.ID {
		t.Fatalf("expected the two sent comments in order, got %#v", pending.Comments)
	}
	for _, c := range pending.Comments {
		if c.ID == neverSent.ID {
			t.Fatalf("unsent comment leaked into the queue: %#v", pending.Comments)
		}
	}

	// The reviewer resolves one through the UI endpoint; it leaves the queue.
	req := httptest.NewRequest(http.MethodPatch, path+"/sessions/"+session.ID+"/feedback/"+sentResolved.ID+"/resolve", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH resolve returned %d: %s", rec.Code, rec.Body.String())
	}

	pending = getJSON[PendingFeedback](t, app.Handler(), path+"/sessions/"+session.ID+"/feedback/pending")
	if len(pending.Comments) != 1 || pending.Comments[0].ID != sentOne.ID {
		t.Fatalf("expected only the unresolved sent comment, got %#v", pending.Comments)
	}

	// Sending the private comment later admits it.
	sendToAgent(t, app, path, session.ID, neverSent.ID)
	pending = getJSON[PendingFeedback](t, app.Handler(), path+"/sessions/"+session.ID+"/feedback/pending")
	if len(pending.Comments) != 2 {
		t.Fatalf("expected newly sent comment in the queue, got %#v", pending.Comments)
	}
}

// TestSendToAgentValidatesAndIsIdempotent: unknown ids fail the request,
// resolved and already-sent ids are skipped without a duplicate event.
func TestSendToAgentValidatesAndIsIdempotent(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	path := scope(t, app)
	session := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})
	first := addComment(t, app, path, session.ID, "main.go", "First.")
	resolved := addComment(t, app, path, session.ID, "main.go", "Resolved already.")
	req := httptest.NewRequest(http.MethodPatch, path+"/sessions/"+session.ID+"/feedback/"+resolved.ID+"/resolve", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve returned %d", rec.Code)
	}

	// Unknown comment id -> 404, nothing marked.
	badReq := httptest.NewRequest(http.MethodPost, path+"/sessions/"+session.ID+"/feedback/send-to-agent",
		bytes.NewReader([]byte(`{"commentIds":["nope"]}`)))
	badRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown comment id, got %d: %s", badRec.Code, badRec.Body.String())
	}

	// Resolved id is skipped, valid id is marked; a resend is a no-op.
	res := sendToAgent(t, app, path, session.ID, first.ID, resolved.ID)
	if res["commentCount"] != float64(1) {
		t.Fatalf("expected only the open comment sent, got %#v", res)
	}
	if skipped, ok := res["skipped"].([]any); !ok || len(skipped) != 1 || skipped[0] != resolved.ID {
		t.Fatalf("expected the resolved comment skipped, got %#v", res["skipped"])
	}
	again := sendToAgent(t, app, path, session.ID, first.ID, resolved.ID)
	if again["commentCount"] != float64(0) {
		t.Fatalf("expected resend to skip everything, got %#v", again)
	}

	rows, err := app.store.db.ListEventsBySession(session.ID, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	events := 0
	for _, row := range rows {
		if row.Type == EventFeedbackSent {
			events++
		}
	}
	if events != 1 {
		t.Fatalf("expected 1 feedback_sent event after resend, got %d", events)
	}
}

// TestStalenessForTracksProjectState exercises the shared staleness helper:
// fresh at creation, diff_changed after the working tree moves, superseded
// once a newer session exists for the project.
func TestStalenessForTracksProjectState(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	path := scope(t, app)
	projectID := onlyProjectID(t, app)
	first := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})

	staleness := func(t *testing.T, sessionID string) string {
		t.Helper()
		row, err := app.store.db.GetSession(sessionID)
		if err != nil {
			t.Fatalf("load session: %v", err)
		}
		return app.StalenessFor(httptest.NewRequest(http.MethodGet, "/", nil), projectID, row)
	}

	if got := staleness(t, first.ID); got != StalenessFresh {
		t.Fatalf("expected fresh right after creation, got %q", got)
	}

	// Move the working tree: the session's diff no longer matches.
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 3 }\n"), 0o644); err != nil {
		t.Fatalf("mutate working tree: %v", err)
	}
	if got := staleness(t, first.ID); got != StalenessDiffChanged {
		t.Fatalf("expected diff_changed after the diff moved, got %q", got)
	}

	// A newer session for the same project supersedes the old one.
	second := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})
	if got := staleness(t, first.ID); got != StalenessSuperseded {
		t.Fatalf("expected superseded after a newer session, got %q", got)
	}
	if got := staleness(t, second.ID); got != StalenessFresh {
		t.Fatalf("expected the newest session fresh, got %q", got)
	}
}

// TestAppliedNotesRecordAndList covers the closing half of the loop:
// recording the note as a feedback_applied event and reading it back.
func TestAppliedNotesRecordAndList(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	path := scope(t, app)
	session := postJSON[Session](t, app.Handler(), path+"/sessions", map[string]string{"mode": "working"})
	comment := addComment(t, app, path, session.ID, "main.go", "Rename value.")

	req := httptest.NewRequest(http.MethodPost, path+"/sessions/"+session.ID+"/feedback/"+comment.ID+"/applied",
		bytes.NewReader([]byte(`{"note":"Renamed value() to count()"}`)))
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST applied returned %d: %s", rec.Code, rec.Body.String())
	}
	var marked map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&marked); err != nil {
		t.Fatalf("decode applied response: %v", err)
	}
	if marked["status"] != "recorded" || marked["commentId"] != comment.ID {
		t.Fatalf("unexpected applied response %#v", marked)
	}

	applied := getJSON[[]AppliedFeedback](t, app.Handler(), path+"/sessions/"+session.ID+"/feedback/applied")
	if len(applied) != 1 || applied[0].CommentID != comment.ID || applied[0].Note != "Renamed value() to count()" {
		t.Fatalf("expected the recorded note, got %#v", applied)
	}

	// Unknown comment id is a clean 404, like resolve.
	bad := httptest.NewRequest(http.MethodPost, path+"/sessions/"+session.ID+"/feedback/missing/applied",
		bytes.NewReader([]byte(`{"note":"x"}`)))
	badRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(badRec, bad)
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown comment, got %d", badRec.Code)
	}
}
