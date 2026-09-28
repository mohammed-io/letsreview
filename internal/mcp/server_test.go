package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/mohammed-io/letsreview/internal/server"
)

func init() {
	openBrowser = func(string) {}
}

func toolNames(t *testing.T, srv *MCPServer) []string {
	t.Helper()
	tools := srv.mcpsrv.ListTools()
	names := make([]string, 0, len(tools))
	for name := range tools {
		names = append(names, name)
	}
	return names
}

func toolDescription(t *testing.T, srv *MCPServer, name string) string {
	t.Helper()
	tool := srv.mcpsrv.GetTool(name)
	if tool == nil {
		t.Fatalf("tool %q not registered", name)
	}
	return tool.Tool.Description
}

func startSession(t *testing.T, srv *MCPServer, repo string) (sessionID string, lastSeq int64) {
	t.Helper()
	// Explicit harness: these tests exercise the event/feedback flows, not
	// the clarify conversation, so they skip needs_input by choosing agy
	// (the pipeline's compiled default) up front.
	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", "")
	if err != nil {
		t.Fatalf("request code review: %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("expected map result, got %T", out)
	}
	sid, _ := m["sessionId"].(string)
	if sid == "" {
		t.Fatal("expected sessionId")
	}
	var seq int64
	switch v := m["lastEventSeq"].(type) {
	case int64:
		seq = v
	case int:
		seq = int64(v)
	case float64:
		seq = int64(v)
	default:
		t.Fatalf("expected numeric lastEventSeq, got %T", m["lastEventSeq"])
	}
	return sid, seq
}

// pendingEvents decodes the get_pending_events envelope with typed events so
// assertions see the same wire shapes the server publishes.
type pendingEvents struct {
	SessionID string               `json:"sessionId"`
	Events    []server.ReviewEvent `json:"events"`
	Count     int                  `json:"count"`
	LastSeq   int64                `json:"lastSeq"`
}

func getPendingEvents(t *testing.T, srv *MCPServer, sessionID string, afterSeq int64) pendingEvents {
	t.Helper()
	out, err := srv.doGetPendingEvents(context.Background(), sessionID, afterSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal pending events: %v", err)
	}
	var decoded pendingEvents
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode pending events: %v", err)
	}
	return decoded
}

// doAPI performs one JSON HTTP call against a review server's API.
func doAPI(t *testing.T, method, url string, body, out any) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, url, payload)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		t.Fatalf("%s %s returned %d: %s", method, url, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("decode response from %s %s: %v (%s)", method, url, err, raw)
		}
	}
}

func postAPI(t *testing.T, base, path string, body, out any) {
	t.Helper()
	doAPI(t, http.MethodPost, "http://"+base+path, body, out)
}

func getAPI(t *testing.T, base, path string, out any) {
	t.Helper()
	doAPI(t, http.MethodGet, "http://"+base+path, nil, out)
}

// projectScope returns the /api/projects/<id> prefix for the project that
// owns repoPath, looked up the same way the UI finds projects.
func projectScope(t *testing.T, base, repoPath string) string {
	t.Helper()
	var projects []server.Project
	getAPI(t, base, "/api/projects", &projects)
	for _, project := range projects {
		if project.RepoPath == repoPath {
			return "/api/projects/" + project.ID
		}
	}
	t.Fatalf("project for %s not registered (%d projects visible)", repoPath, len(projects))
	return ""
}

// addFeedback adds one human comment through the UI's API and returns the
// comment id.
func addFeedback(t *testing.T, base, scope, sessionID string) string {
	t.Helper()
	var feedback server.Feedback
	postAPI(t, base, scope+"/sessions/"+sessionID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   2,
		"body":      "Fix this",
	}, &feedback)
	if feedback.ID == "" {
		t.Fatal("expected feedback id")
	}
	return feedback.ID
}

func TestMCPToolsRegistered(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	names := toolNames(t, srv)
	expected := []string{"request_code_review", "get_pending_events", "get_review_result", "cancel_review", "resolve_feedback", "submit_explanation", "get_feedback", "mark_feedback_applied"}
	for _, name := range expected {
		found := false
		for _, n := range names {
			if n == name {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected tool %q in %v", name, names)
		}
	}
	forbidden := []string{"wait_for_review_event", "wait_for_explanation_request", "get_explanation_requests", "subscribe_review_events", "unsubscribe_review_events"}
	for _, name := range forbidden {
		for _, n := range names {
			if n == name {
				t.Fatalf("forbidden tool %q still present", name)
			}
		}
	}
}

func TestMCPToolsDescriptionsMentionGetPendingEvents(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	if desc := toolDescription(t, srv, "request_code_review"); !strings.Contains(desc, "get_pending_events") {
		t.Fatal("request_code_review must mention get_pending_events")
	}
	if desc := toolDescription(t, srv, "get_pending_events"); !strings.Contains(desc, "never blocks") {
		t.Fatal("get_pending_events must say it never blocks")
	}
}

func TestMCPRunServesInitialize(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}` + "\n"
	var output strings.Builder
	done := make(chan struct{})
	go func() {
		srv.Run(ctx, strings.NewReader(input), &output)
		close(done)
	}()
	<-done
	if !strings.Contains(output.String(), "letsreview") {
		t.Fatalf("expected server info in initialize response, got %s", output.String())
	}
}

// TestMCPOwnEmbeddedServerIsNotJoined pins the join-vs-own split: with
// nothing listening on the address the MCP server starts (and owns) its
// embedded HTTP server.
func TestMCPOwnEmbeddedServerIsNotJoined(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", "")
	if err != nil {
		t.Fatalf("request code review: %v", err)
	}
	if srv.joined {
		t.Fatal("expected the embedded (own) path, not a join")
	}
	m := out.(map[string]any)
	if _, ok := m["lastEventSeq"]; !ok {
		t.Fatal("expected lastEventSeq in request_code_review response")
	}
	if _, ok := m["sessionId"]; !ok {
		t.Fatal("expected sessionId in request_code_review response")
	}
	if projectID, _ := m["projectID"].(string); projectID == "" {
		t.Fatal("expected projectID in request_code_review response")
	}
}

// TestMCPRequestCodeReviewRejectsBadRepo keeps the repo validation error a
// clean tool error: the server answers 400 and the MCP layer wraps it.
func TestMCPRequestCodeReviewRejectsBadRepo(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	// Explicit harness so the request proceeds past clarify to project
	// registration, where the missing repo fails with a clean tool error.
	if _, err := srv.doRequestCodeReview(context.Background(), filepath.Join(t.TempDir(), "missing"), "working", "", "", "agy", ""); err == nil {
		t.Fatal("expected error for missing repo")
	}
}

func TestMCPGetPendingEventsReturnsEmpty(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	out := getPendingEvents(t, srv, sessionID, lastSeq)
	if out.Count != 0 {
		t.Fatalf("expected 0 events, got %v", out)
	}
	if out.LastSeq != lastSeq {
		t.Fatalf("expected lastSeq %d, got %d", lastSeq, out.LastSeq)
	}
}

func TestMCPGetPendingEventsReturnsReviewSubmitted(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	addFeedback(t, base, scope, sessionID)
	var submit struct {
		Status       string `json:"status"`
		CommentCount int    `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" || submit.CommentCount != 1 {
		t.Fatalf("expected submitted review with 1 comment, got %+v", submit)
	}

	out := getPendingEvents(t, srv, sessionID, lastSeq)
	if out.Count == 0 {
		t.Fatal("expected at least 1 event")
	}
	if out.LastSeq <= lastSeq {
		t.Fatalf("expected lastSeq > %d, got %d", lastSeq, out.LastSeq)
	}
	found := false
	for _, event := range out.Events {
		if event.Type == "review_submitted" && event.Review != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected review_submitted event, got %+v", out.Events)
	}
}

func TestMCPGetPendingEventsReturnsExplanationRequested(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	postAPI(t, base, scope+"/sessions/"+sessionID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	}, &map[string]any{})

	out := getPendingEvents(t, srv, sessionID, lastSeq)
	if out.Count == 0 {
		t.Fatal("expected at least 1 event")
	}
	found := false
	for _, event := range out.Events {
		if event.Type == "explanation_requested" && event.ExplanationRequest != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected explanation_requested event, got %+v", out.Events)
	}
}

func TestMCPSubmitExplanationRoundTrip(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	postAPI(t, base, scope+"/sessions/"+sessionID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	}, &map[string]any{})

	out, err := srv.doSubmitExplanation(context.Background(), sessionID, "main.go", 1, 3, "This function returns a value.")
	if err != nil {
		t.Fatalf("submit explanation: %v", err)
	}
	m := out.(map[string]any)
	if m["status"] != "submitted" {
		t.Fatal("expected explanation submitted")
	}
	if id, _ := m["explanationId"].(string); id == "" {
		t.Fatal("expected explanationId from the created explanation")
	}

	events := getPendingEvents(t, srv, sessionID, lastSeq)
	if events.Count < 2 {
		t.Fatalf("expected 2 events, got %v", events)
	}
	found := false
	for _, event := range events.Events {
		if event.Type == "explanation_submitted" && event.Explanation != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected explanation_submitted event, got %+v", events.Events)
	}
}

func TestMCPGetPendingEventsIncrementsSeq(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	var submit map[string]any
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)

	out1 := getPendingEvents(t, srv, sessionID, lastSeq)
	if out1.Count != 1 {
		t.Fatalf("expected 1 event, got %v", out1)
	}

	out2 := getPendingEvents(t, srv, sessionID, out1.LastSeq)
	if out2.Count != 0 {
		t.Fatalf("expected 0 events after catchup, got %v", out2)
	}
}

func TestMCPGetReviewResultNotSubmitted(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	if _, err := srv.doGetReviewResult(context.Background(), "nonexistent"); err == nil {
		t.Fatal("expected error for unknown session")
	}

	repo := makeMCPRepo(t)
	sessionID, _ := startSession(t, srv, repo)
	if _, err := srv.doGetReviewResult(context.Background(), sessionID); err == nil || !strings.Contains(err.Error(), "no review") {
		t.Fatalf("expected no-review error, got %v", err)
	}
}

func TestMCPCancelReviewDeletesSession(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, _ := startSession(t, srv, repo)

	out, err := srv.doCancelReview(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("cancel review: %v", err)
	}
	m, ok := out.(map[string]string)
	if !ok || m["status"] != "cancelled" {
		t.Fatalf("expected cancelled status, got %#v", out)
	}

	// The cancel must have reached the server: the session is gone, so a
	// second cancel resolves no owning project and fails cleanly.
	if _, err := srv.doCancelReview(context.Background(), sessionID); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected clean not-found error after cancel, got %v", err)
	}
}

func TestMCPResolveFeedbackUnknown(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	if _, err := srv.doResolveFeedback(context.Background(), "nonexistent", "abc"); err == nil {
		t.Fatal("expected error")
	}

	repo := makeMCPRepo(t)
	sessionID, _ := startSession(t, srv, repo)
	_, err := srv.doResolveFeedback(context.Background(), sessionID, "missing-comment")
	if err == nil || !strings.Contains(err.Error(), "not found in session") {
		t.Fatalf("expected clean comment-not-found error, got %v", err)
	}
}

func TestMCPSubmitExplanationFailsForUnknownSession(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	if _, err := srv.doSubmitExplanation(context.Background(), "nonexistent", "main.go", 1, 3, "test"); err == nil {
		t.Fatal("expected error")
	}
}

func TestMCPErrorResultHasPrefix(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	res, err := srv.handleGetReviewResult(t.Context(), callRequest(t, "get_review_result", map[string]any{"sessionId": "nonexistent"}))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	text := resultText(t, res)
	if !strings.Contains(text, "Error:") {
		t.Fatalf("expected error prefix, got %s", text)
	}
}

// startRootServer boots a real owning server on a file-backed database at a
// spare address — the same surface `letsreview <repo> --db …` serves.
func startRootServer(t *testing.T, repo string) (base string, stop func()) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "review.db")
	app, err := server.New(repo, server.WithDBPath(dbPath))
	if err != nil {
		t.Fatalf("new root server: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("spare listen: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = app.Serve(listener)
	}()
	return listener.Addr().String(), func() {
		// Close() stops the reaper and the database; the listener must
		// close too, or Serve never returns.
		_ = listener.Close()
		_ = app.Close()
		<-done
	}
}

// TestMCPEndToEndAgainstJoinedRootServer is the acceptance flow: a root
// server owns a file DB, the MCP server joins its address, the reviewer adds
// comments through the UI API, the agent resolves one, the review carries
// only the unresolved comment, and the result matches.
func TestMCPEndToEndAgainstJoinedRootServer(t *testing.T) {
	repo := makeMCPRepo(t)
	base, stop := startRootServer(t, repo)
	defer stop()

	srv := newTestMCPServer(t, base)
	sessionID, lastSeq := startSession(t, srv, repo)
	if !srv.joined {
		t.Fatal("expected the MCP server to join the listening root server")
	}
	scope := projectScope(t, base, repo)

	// The project registration must go through the same endpoint the CLI
	// uses — the joined server's list is the proof.
	var projects []server.Project
	getAPI(t, base, "/api/projects", &projects)
	if len(projects) != 1 || projects[0].RepoPath != repo {
		t.Fatalf("expected the joined server to hold exactly the fixture project, got %+v", projects)
	}

	first := addFeedback(t, base, scope, sessionID)
	second := addFeedback(t, base, scope, sessionID)

	// Agent resolves one comment through the tool; the session keeps both
	// comments with the first marked resolved.
	resolved, err := srv.doResolveFeedback(context.Background(), sessionID, first)
	if err != nil {
		t.Fatalf("resolve feedback: %v", err)
	}
	if m := resolved.(map[string]string); m["status"] != "resolved" || m["commentId"] != first {
		t.Fatalf("unexpected resolve result %v", m)
	}
	var session server.Session
	getAPI(t, base, scope+"/sessions/"+sessionID, &session)
	if len(session.Feedback) != 2 {
		t.Fatalf("expected both comments kept, got %d", len(session.Feedback))
	}
	for _, fb := range session.Feedback {
		want := fb.ID == first
		if fb.Resolved != want {
			t.Fatalf("comment %s resolved=%v, want %v", fb.ID, fb.Resolved, want)
		}
	}

	// Unknown comment id must be a clean tool error, never a crash.
	if _, err := srv.doResolveFeedback(context.Background(), sessionID, "missing-comment"); err == nil || !strings.Contains(err.Error(), "not found in session") {
		t.Fatalf("expected clean not-found error, got %v", err)
	}

	// The reviewer submits: only the unresolved comment reaches the agent.
	var submit struct {
		Status       string `json:"status"`
		CommentCount int    `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" || submit.CommentCount != 1 {
		t.Fatalf("expected submit with only the unresolved comment, got %+v", submit)
	}

	// get_review_result matches what the UI submitted.
	out, err := srv.doGetReviewResult(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	review, ok := out.(ReviewResultPayload)
	if !ok {
		t.Fatalf("expected ReviewResultPayload, got %T", out)
	}
	if review.SessionID != sessionID || len(review.Comments) != 1 {
		t.Fatalf("expected 1 comment for %s, got %+v", sessionID, review)
	}
	if review.Comments[0].ID != second || review.Comments[0].Resolved {
		t.Fatalf("expected the unresolved comment %s, got %+v", second, review.Comments[0])
	}
	if review.Summary == "" || len(review.Files) == 0 || review.RepoPath != repo {
		t.Fatalf("expected review payload with summary/files/repoPath, got %+v", review)
	}

	// The event stream announces the submission with the same payload.
	events := getPendingEvents(t, srv, sessionID, lastSeq)
	if events.Count == 0 || events.LastSeq <= lastSeq {
		t.Fatalf("expected fresh events after submit, got %+v", events)
	}
	var submitted *server.ReviewEvent
	for i := range events.Events {
		if events.Events[i].Type == "review_submitted" {
			submitted = &events.Events[i]
		}
	}
	if submitted == nil || submitted.Review == nil || len(submitted.Review.Comments) != 1 {
		t.Fatalf("expected review_submitted carrying one comment, got %+v", events.Events)
	}

	// Explanations flow: request (UI API) -> agent submits -> event lands.
	postAPI(t, base, scope+"/sessions/"+sessionID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	}, &map[string]any{})
	expl, err := srv.doSubmitExplanation(context.Background(), sessionID, "main.go", 1, 3, "Guard is in the caller.")
	if err != nil {
		t.Fatalf("submit explanation: %v", err)
	}
	if m := expl.(map[string]any); m["status"] != "submitted" {
		t.Fatalf("unexpected explanation result %v", m)
	}
	after := getPendingEvents(t, srv, sessionID, submitted.Seq)
	found := false
	for _, event := range after.Events {
		if event.Type == "explanation_submitted" && event.Explanation != nil && event.Explanation.Body == "Guard is in the caller." {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected explanation_submitted event, got %+v", after.Events)
	}
}

// TestMCPJoinRejectsForeignListener: an address held by a non-letsreview
// process must fail fast, not silently mangle tool calls.
func TestMCPJoinRejectsForeignListener(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("spare listen: %v", err)
	}
	defer listener.Close()

	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, listener.Addr().String())
	if _, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", ""); err == nil || !strings.Contains(err.Error(), "non-letsreview") {
		t.Fatalf("expected foreign-listener error, got %v", err)
	}
}

func makeMCPRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runMCP(t, dir, "git", "init")
	runMCP(t, dir, "git", "config", "user.email", "test@example.com")
	runMCP(t, dir, "git", "config", "user.name", "Test User")
	runMCP(t, dir, "git", "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	runMCP(t, dir, "git", "add", "main.go")
	runMCP(t, dir, "git", "commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\nfunc added() bool { return true }\n"), 0o644); err != nil {
		t.Fatalf("write changed file: %v", err)
	}
	return dir
}

func runMCP(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
	}
}

func callRequest(_ *testing.T, name string, args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Name: name, Arguments: args}}
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("expected content in tool result")
	}
	return mcp.GetTextFromContent(res.Content[0])
}

// TestMCPEmbeddedOpensConfiguredDB pins the mcp command's owner contract:
// with NewMCPServerWithDB (the --db path), the embedded server opens that
// exact file — not a throwaway temp-dir database — and join mode is
// unaffected (joiners never open a store at all).
func TestMCPEmbeddedOpensConfiguredDB(t *testing.T) {
	repo := makeMCPRepo(t)
	dbPath := filepath.Join(t.TempDir(), "mcp-review.db")

	srv := newTestMCPServerWithDB(t, "127.0.0.1:0", dbPath)
	if _, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", ""); err != nil {
		t.Fatalf("request code review: %v", err)
	}

	st := srv.embeddedStore()
	if st == nil {
		t.Fatal("expected the embedded server to be running (owner mode)")
	}
	if got := st.Path(); got != dbPath {
		t.Fatalf("embedded store opened %q, want the configured %q", got, dbPath)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected the configured database file on disk: %v", err)
	}

	// Under the store lock a second embedded owner cannot silently take
	// over the same file: the open fails cleanly with the join hint, and
	// the refused owner keeps no embedded store (it must join the running
	// server with -a instead).
	srv2 := NewMCPServerWithDB("127.0.0.1:0", dbPath)
	if _, err := srv2.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", ""); err == nil || !strings.Contains(err.Error(), "database in use") {
		t.Fatalf("expected clean database-in-use error for the second owner, got %v", err)
	}
	if srv2.embeddedStore() != nil {
		t.Fatal("expected the refused owner to hold no embedded store")
	}
}

// needsInputPayload decodes the clarify answer with typed fields so the
// option list is compared exactly as the calling agent receives it.
type needsInputPayload struct {
	Status   string          `json:"status"`
	Question string          `json:"question"`
	Options  []harnessOption `json:"options"`
}

// startedPayload decodes the started envelope including the harness echo.
type startedPayload struct {
	Status       string     `json:"status"`
	SessionID    string     `json:"sessionId"`
	URL          string     `json:"url"`
	ProjectID    string     `json:"projectID"`
	Files        int        `json:"files"`
	Summary      string     `json:"summary"`
	LastEventSeq int64      `json:"lastEventSeq"`
	Harness      string     `json:"harness"`
	Model        string     `json:"model"`
	Passes       []passPlan `json:"passes"`
}

func decodeResult[T any](t *testing.T, out any) T {
	t.Helper()
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var decoded T
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	return decoded
}

// isolatedHome points the global config path at an empty temp dir so the
// developer machine's ~/.letsreview/config.toml cannot leak into the
// harness resolution under test.
func isolatedHome(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
}

// writeRepoConfig drops a .letsreview/config.toml into the fixture repo.
func writeRepoConfig(t *testing.T, repo, content string) {
	t.Helper()
	dir := filepath.Join(repo, ".letsreview")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// TestMCPRequestCodeReviewHarnessResolution walks the clarify matrix:
// explicit params override the project config, which overrides the global
// config; nothing configured means needs_input with the exact option list;
// unknown harness names fail closed naming the supported options.
func TestMCPRequestCodeReviewHarnessResolution(t *testing.T) {
	isolatedHome(t)

	wantOptions := []harnessOption{
		{Name: "agy", DefaultModel: "gemini-3.8-flash-low", StructuredOutput: true, ReadOnlySandbox: true},
		{Name: "codex", DefaultModel: "gemini-3.8-flash-low", StructuredOutput: true, ReadOnlySandbox: true},
		{Name: "opencode", DefaultModel: "gemini-3.8-flash-low", StructuredOutput: true},
	}

	cases := []struct {
		name         string
		config       string
		harnessParam string
		modelParam   string
		wantErr      string
		wantHarness  string
		wantModel    string
		wantPasses   []passPlan
	}{
		{
			name: "no config and no params asks which harness",
		},
		{
			name:        "shared config harness starts and echoes",
			config:      "[harness]\nname = \"codex\"\nmodel = \"gpt-5.6-terra\"\n",
			wantHarness: "codex",
			wantModel:   "gpt-5.6-terra",
			wantPasses: []passPlan{
				{Name: "layers", Harness: "codex", Model: "gpt-5.6-terra"},
				{Name: "describe", Harness: "codex", Model: "gpt-5.6-terra"},
				{Name: "security", Harness: "codex", Model: "gpt-5.6-terra"},
				{Name: "review", Harness: "codex", Model: "gpt-5.6-terra"},
			},
		},
		{
			name:        "layers pass override wins the gate and the echo",
			config:      "[harness]\nname = \"agy\"\nmodel = \"gemini-3.8-flash-low\"\n\n[harness.layers]\nname = \"codex\"\nmodel = \"gpt-5.6-terra\"\n",
			wantHarness: "codex",
			wantModel:   "gpt-5.6-terra",
			wantPasses: []passPlan{
				{Name: "layers", Harness: "codex", Model: "gpt-5.6-terra"},
				{Name: "describe", Harness: "agy", Model: "gemini-3.8-flash-low"},
				{Name: "security", Harness: "agy", Model: "gemini-3.8-flash-low"},
				{Name: "review", Harness: "agy", Model: "gemini-3.8-flash-low"},
			},
		},
		{
			name:         "explicit params override config",
			config:       "[harness]\nname = \"codex\"\nmodel = \"gpt-5.6-terra\"\n",
			harnessParam: "agy",
			modelParam:   "gemini-3.8-flash-low",
			wantHarness:  "agy",
			wantModel:    "gemini-3.8-flash-low",
			wantPasses: []passPlan{
				{Name: "layers", Harness: "agy", Model: "gemini-3.8-flash-low"},
				{Name: "describe", Harness: "agy", Model: "gemini-3.8-flash-low"},
				{Name: "security", Harness: "agy", Model: "gemini-3.8-flash-low"},
				{Name: "review", Harness: "agy", Model: "gemini-3.8-flash-low"},
			},
		},
		{
			name:         "explicit harness without model falls back to the default",
			harnessParam: "codex",
			wantHarness:  "codex",
			wantModel:    "gemini-3.8-flash-low",
			wantPasses: []passPlan{
				{Name: "layers", Harness: "codex", Model: "gemini-3.8-flash-low"},
				{Name: "describe", Harness: "codex", Model: "gemini-3.8-flash-low"},
				{Name: "security", Harness: "codex", Model: "gemini-3.8-flash-low"},
				{Name: "review", Harness: "codex", Model: "gemini-3.8-flash-low"},
			},
		},
		{
			name:         "unknown harness param fails closed naming options",
			harnessParam: "claude",
			wantErr:      "unknown harness \"claude\"; supported harnesses: agy, codex, opencode",
		},
		{
			name:    "unknown config harness fails closed naming options",
			config:  "[harness]\nname = \"cursor\"\n",
			wantErr: "supported harnesses: agy, codex, opencode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := makeMCPRepo(t)
			if tc.config != "" {
				writeRepoConfig(t, repo, tc.config)
			}
			srv := newTestMCPServer(t, "127.0.0.1:0")
			out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", tc.harnessParam, tc.modelParam)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("request code review: %v", err)
			}
			if tc.wantHarness == "" {
				got := decodeResult[needsInputPayload](t, out)
				if got.Status != "needs_input" {
					t.Fatalf("expected needs_input, got %+v", got)
				}
				if got.Question != clarifyQuestion {
					t.Fatalf("unexpected question %q", got.Question)
				}
				if !reflect.DeepEqual(got.Options, wantOptions) {
					t.Fatalf("options mismatch:\n got %+v\nwant %+v", got.Options, wantOptions)
				}
				return
			}
			got := decodeResult[startedPayload](t, out)
			if got.Status != "started" {
				t.Fatalf("expected started, got %+v", got)
			}
			if got.SessionID == "" || got.URL == "" || got.ProjectID == "" {
				t.Fatalf("expected a real session, got %+v", got)
			}
			if got.Harness != tc.wantHarness || got.Model != tc.wantModel {
				t.Fatalf("echo mismatch: got %s/%s, want %s/%s", got.Harness, got.Model, tc.wantHarness, tc.wantModel)
			}
			if !reflect.DeepEqual(got.Passes, tc.wantPasses) {
				t.Fatalf("passes mismatch:\n got %+v\nwant %+v", got.Passes, tc.wantPasses)
			}
		})
	}
}

// TestMCPRequestCodeReviewNeedsInputHasNoSideEffects: the clarify question
// fires before any registration, session, or heartbeat — the conversation
// has not started yet.
func TestMCPRequestCodeReviewNeedsInputHasNoSideEffects(t *testing.T) {
	isolatedHome(t)
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")

	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "", "")
	if err != nil {
		t.Fatalf("request code review: %v", err)
	}
	if got := decodeResult[needsInputPayload](t, out); got.Status != "needs_input" {
		t.Fatalf("expected needs_input, got %+v", got)
	}

	var projects []server.Project
	if err := srv.api(context.Background(), http.MethodGet, "/api/projects", nil, &projects); err != nil {
		t.Fatalf("list projects: %v", err)
	}
	if len(projects) != 0 {
		t.Fatalf("needs_input must not register the project, got %+v", projects)
	}
}

// TestMCPRequestCodeReviewClarifyToolResultShapes pins the wire contract:
// needs_input is a normal tool result (the calling agent relays it), while
// an unknown harness is an error result naming the valid options.
func TestMCPRequestCodeReviewClarifyToolResultShapes(t *testing.T) {
	isolatedHome(t)
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")

	res, err := srv.handleRequestCodeReview(context.Background(), callRequest(t, "request_code_review", map[string]any{"repoPath": repo}))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if res.IsError {
		t.Fatalf("needs_input must be a normal tool result, got error result %s", resultText(t, res))
	}
	var clarify needsInputPayload
	if err := json.Unmarshal([]byte(resultText(t, res)), &clarify); err != nil {
		t.Fatalf("decode needs_input text: %v", err)
	}
	if clarify.Status != "needs_input" || clarify.Question != clarifyQuestion || len(clarify.Options) != 3 {
		t.Fatalf("expected needs_input payload with question and options, got %+v", clarify)
	}

	res, err = srv.handleRequestCodeReview(context.Background(), callRequest(t, "request_code_review", map[string]any{"repoPath": repo, "harness": "nope"}))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("unknown harness must be an error result, got %s", resultText(t, res))
	}
	if text := resultText(t, res); !strings.Contains(text, "agy, codex, opencode") {
		t.Fatalf("error must name the valid options, got %s", text)
	}
}

// TestMCPRequestCodeReviewDescriptionDocumentsClarify keeps the tool's
// self-description in sync with the clarify contract and schema.
func TestMCPRequestCodeReviewDescriptionDocumentsClarify(t *testing.T) {
	srv := newTestMCPServer(t, "127.0.0.1:0")
	desc := toolDescription(t, srv, "request_code_review")
	for _, want := range []string{"needs_input", "harness", "model", "passes"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("request_code_review description must mention %q", want)
		}
	}
	tool := srv.mcpsrv.GetTool("request_code_review")
	if tool == nil {
		t.Fatal("request_code_review not registered")
	}
	for _, key := range []string{"harness", "model"} {
		if _, ok := tool.Tool.InputSchema.Properties[key]; !ok {
			t.Fatalf("request_code_review schema missing %q property", key)
		}
	}
}

// TestMCPEndToEndClarifyOwnServer runs the full conversational flow in
// embedded-owner mode: clarify, re-call with the user's choice, echo, then
// feedback, resolution, submission, and result through the same server.
func TestMCPEndToEndClarifyOwnServer(t *testing.T) {
	isolatedHome(t)
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")

	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "", "")
	if err != nil {
		t.Fatalf("clarify request: %v", err)
	}
	first := decodeResult[needsInputPayload](t, out)
	if first.Status != "needs_input" || first.Question != clarifyQuestion {
		t.Fatalf("expected the clarify question, got %+v", first)
	}

	out, err = srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "agy", "")
	if err != nil {
		t.Fatalf("start after clarify: %v", err)
	}
	started := decodeResult[startedPayload](t, out)
	if started.Status != "started" || started.Harness != "agy" || started.Model != "gemini-3.8-flash-low" {
		t.Fatalf("expected started echo of the user's choice, got %+v", started)
	}
	if started.SessionID == "" || started.URL == "" || started.ProjectID == "" {
		t.Fatalf("expected session details in the started payload, got %+v", started)
	}

	// The conversational flow completes on the embedded server: two
	// comments, one resolved, submission carries only the unresolved one.
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)
	firstComment := addFeedback(t, base, scope, started.SessionID)
	secondComment := addFeedback(t, base, scope, started.SessionID)
	resolved, err := srv.doResolveFeedback(context.Background(), started.SessionID, firstComment)
	if err != nil {
		t.Fatalf("resolve feedback: %v", err)
	}
	if m := resolved.(map[string]string); m["status"] != "resolved" {
		t.Fatalf("unexpected resolve result %v", m)
	}

	var submit struct {
		Status       string `json:"status"`
		CommentCount int    `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+started.SessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" || submit.CommentCount != 1 {
		t.Fatalf("expected submission with the unresolved comment only, got %+v", submit)
	}

	reviewOut, err := srv.doGetReviewResult(context.Background(), started.SessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	review, ok := reviewOut.(ReviewResultPayload)
	if !ok || len(review.Comments) != 1 || review.Comments[0].ID != secondComment || review.Comments[0].Resolved {
		t.Fatalf("expected the unresolved comment %s in the result, got %+v", secondComment, reviewOut)
	}

	events := getPendingEvents(t, srv, started.SessionID, started.LastEventSeq)
	found := false
	for _, event := range events.Events {
		if event.Type == "review_submitted" && event.Review != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected review_submitted event after %d, got %+v", started.LastEventSeq, events.Events)
	}
}

// TestMCPEndToEndClarifyJoinedRootServer mirrors the flow in join mode: the
// MCP server attaches to a test root server and clarify/echo behave
// identically there.
func TestMCPEndToEndClarifyJoinedRootServer(t *testing.T) {
	isolatedHome(t)
	repo := makeMCPRepo(t)
	base, stop := startRootServer(t, repo)
	defer stop()

	srv := newTestMCPServer(t, base)
	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "", "")
	if err != nil {
		t.Fatalf("clarify request: %v", err)
	}
	if first := decodeResult[needsInputPayload](t, out); first.Status != "needs_input" {
		t.Fatalf("expected needs_input before any start, got %+v", first)
	}

	out, err = srv.doRequestCodeReview(context.Background(), repo, "working", "", "", "codex", "gpt-5.6-terra")
	if err != nil {
		t.Fatalf("start after clarify: %v", err)
	}
	if !srv.joined {
		t.Fatal("expected the MCP server to join the listening root server")
	}
	started := decodeResult[startedPayload](t, out)
	if started.Status != "started" || started.Harness != "codex" || started.Model != "gpt-5.6-terra" {
		t.Fatalf("expected started echo of codex/gpt-5.6-terra, got %+v", started)
	}
	for _, pass := range started.Passes {
		if pass.Harness != "codex" || pass.Model != "gpt-5.6-terra" {
			t.Fatalf("expected every pass to echo the explicit choice, got %+v", started.Passes)
		}
	}

	scope := projectScope(t, base, repo)
	addFeedback(t, base, scope, started.SessionID)
	var submit struct {
		Status       string `json:"status"`
		CommentCount int    `json:"commentCount"`
	}
	postAPI(t, base, scope+"/sessions/"+started.SessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" || submit.CommentCount != 1 {
		t.Fatalf("expected submission with the one comment, got %+v", submit)
	}

	events := getPendingEvents(t, srv, started.SessionID, started.LastEventSeq)
	found := false
	for _, event := range events.Events {
		if event.Type == "review_submitted" && event.Review != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected review_submitted event through the joined server, got %+v", events.Events)
	}
}

// newTestMCPServer builds a handler-test server with HOME pointed at an
// empty temp dir, so the developer's real ~/.letsreview/config.toml cannot
// leak into expectations (or fail strict decoding). NewMCPServerWithDB
// variant keeps the configured-DB contract while isolating HOME the same
// way.
func newTestMCPServer(t *testing.T, addr string) *MCPServer {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	return NewMCPServer(addr)
}

func newTestMCPServerWithDB(t *testing.T, addr, dbPath string) *MCPServer {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	return NewMCPServerWithDB(addr, dbPath)
}
