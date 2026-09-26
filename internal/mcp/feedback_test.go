package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/server"
)

// getFeedback decodes the get_feedback tool result.
func getFeedback(t *testing.T, srv *MCPServer, sessionID string) FeedbackPayload {
	t.Helper()
	out, err := srv.doGetFeedback(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get feedback: %v", err)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal feedback: %v", err)
	}
	var pending FeedbackPayload
	if err := json.Unmarshal(encoded, &pending); err != nil {
		t.Fatalf("decode feedback: %v", err)
	}
	return pending
}

// sendComments drives the UI's send-to-agent endpoint on base.
func sendComments(t *testing.T, base, scope, sessionID string, ids ...string) {
	t.Helper()
	postAPI(t, base, scope+"/sessions/"+sessionID+"/feedback/send-to-agent", map[string]any{"commentIds": ids}, &map[string]any{})
}

// TestMCPGetFeedbackGateHidesUnsent pins the gate: a comment the reviewer
// never sent is invisible to get_feedback, the sent one is listed fresh.
func TestMCPGetFeedbackGateHidesUnsent(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, _ := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	sentOne := addFeedback(t, base, scope, sessionID)
	addFeedback(t, base, scope, sessionID)

	pending := getFeedback(t, srv, sessionID)
	if len(pending.Comments) != 0 {
		t.Fatalf("expected nothing before the send, got %#v", pending.Comments)
	}

	sendComments(t, base, scope, sessionID, sentOne)

	pending = getFeedback(t, srv, sessionID)
	if len(pending.Comments) != 1 || pending.Comments[0].ID != sentOne {
		t.Fatalf("expected exactly the sent comment, got %#v", pending.Comments)
	}
	if pending.Comments[0].Status != "fresh" || pending.Comments[0].Body == "" {
		t.Fatalf("expected fresh status and body, got %#v", pending.Comments[0])
	}
	if pending.Staleness != "fresh" {
		t.Fatalf("expected fresh session staleness, got %q", pending.Staleness)
	}
}

// TestMCPFeedbackLoopOwnServer is the full loop in embedded (own) mode:
// send 2 comments via the UI API, the agent sees both, applies one with a
// note, and the review then carries only the remaining unresolved comment.
func TestMCPFeedbackLoopOwnServer(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)
	if srv.joined {
		t.Fatal("expected the embedded (own) path")
	}
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	first := addFeedback(t, base, scope, sessionID)
	second := addFeedback(t, base, scope, sessionID)
	sendComments(t, base, scope, sessionID, first, second)

	pending := getFeedback(t, srv, sessionID)
	if len(pending.Comments) != 2 {
		t.Fatalf("expected both comments in the queue, got %#v", pending.Comments)
	}

	// The feedback_sent event reaches the agent's event poll.
	events := getPendingEvents(t, srv, sessionID, lastSeq)
	sentSeen := false
	for _, event := range events.Events {
		if event.Type == "feedback_sent" {
			sentSeen = true
		}
	}
	if !sentSeen {
		t.Fatalf("expected a feedback_sent event, got %+v", events.Events)
	}

	// Unknown and unsent comments are clean tool errors, never crashes.
	if _, err := srv.doMarkFeedbackApplied(context.Background(), sessionID, "missing-comment", ""); err == nil || !strings.Contains(err.Error(), "has not been sent") {
		t.Fatalf("expected clean gate error for unknown comment, got %v", err)
	}

	// The agent applies the first comment with a note.
	applied, err := srv.doMarkFeedbackApplied(context.Background(), sessionID, first, "Renamed value() to count()")
	if err != nil {
		t.Fatalf("mark feedback applied: %v", err)
	}
	if m := applied.(map[string]string); m["status"] != "applied" || m["commentId"] != first {
		t.Fatalf("unexpected applied result %v", m)
	}

	// The note is readable through the UI's applied-notes endpoint.
	var notes []map[string]any
	getAPI(t, base, scope+"/sessions/"+sessionID+"/feedback/applied", &notes)
	if len(notes) != 1 || notes[0]["commentId"] != first || notes[0]["note"] != "Renamed value() to count()" {
		t.Fatalf("expected the applied note, got %#v", notes)
	}

	// Submitting now carries only the comment the agent did not close.
	var submit struct {
		Status       string `json:"status"`
		CommentCount int    `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" || submit.CommentCount != 1 {
		t.Fatalf("expected submit with only the open comment, got %+v", submit)
	}

	out, err := srv.doGetReviewResult(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	review := out.(ReviewResultPayload)
	if len(review.Comments) != 1 || review.Comments[0].ID != second {
		t.Fatalf("expected only the unresolved comment %s, got %+v", second, review.Comments)
	}
}

// TestMCPFeedbackLoopJoinedRootServer mirrors the loop against a joined
// root server — the acceptance flow of the ticket.
func TestMCPFeedbackLoopJoinedRootServer(t *testing.T) {
	repo := makeMCPRepo(t)
	base, stop := startRootServer(t, repo)
	defer stop()

	srv := newTestMCPServer(t, base)
	sessionID, _ := startSession(t, srv, repo)
	if !srv.joined {
		t.Fatal("expected the MCP server to join the listening root server")
	}
	scope := projectScope(t, base, repo)

	first := addFeedback(t, base, scope, sessionID)
	second := addFeedback(t, base, scope, sessionID)
	sendComments(t, base, scope, sessionID, first, second)

	pending := getFeedback(t, srv, sessionID)
	if len(pending.Comments) != 2 {
		t.Fatalf("expected both comments in the queue, got %#v", pending.Comments)
	}

	if _, err := srv.doMarkFeedbackApplied(context.Background(), sessionID, second, "Added the missing guard"); err != nil {
		t.Fatalf("mark feedback applied: %v", err)
	}

	// The applied comment is resolved on the shared server and gone from
	// the queue; the other stays.
	var session server.Session
	getAPI(t, base, scope+"/sessions/"+sessionID, &session)
	for _, fb := range session.Feedback {
		want := fb.ID == second
		if fb.Resolved != want {
			t.Fatalf("comment %s resolved=%v, want %v", fb.ID, fb.Resolved, want)
		}
	}
	pending = getFeedback(t, srv, sessionID)
	if len(pending.Comments) != 1 || pending.Comments[0].ID != first {
		t.Fatalf("expected only %s left in the queue, got %#v", first, pending.Comments)
	}

	var submit struct {
		CommentCount int `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)
	if submit.CommentCount != 1 {
		t.Fatalf("expected submit with only the open comment, got %+v", submit)
	}
	out, err := srv.doGetReviewResult(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	review := out.(ReviewResultPayload)
	if len(review.Comments) != 1 || review.Comments[0].ID != first {
		t.Fatalf("expected only the unresolved comment %s, got %+v", first, review.Comments)
	}
}

// TestMCPMarkFeedbackAppliedUnknownSession: an unknown session fails with
// the same clean error the other tools produce.
func TestMCPMarkFeedbackAppliedUnknownSession(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	if _, err := srv.doMarkFeedbackApplied(context.Background(), "nonexistent", "abc", ""); err == nil {
		t.Fatal("expected error for unknown session")
	}
}
