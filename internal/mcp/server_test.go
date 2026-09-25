package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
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
	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "")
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

func TestMCPToolsRegistered(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
	names := toolNames(t, srv)
	expected := []string{"request_code_review", "get_pending_events", "get_review_result", "cancel_review", "resolve_feedback", "submit_explanation"}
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
	srv := NewMCPServer("127.0.0.1:0")
	if desc := toolDescription(t, srv, "request_code_review"); !strings.Contains(desc, "get_pending_events") {
		t.Fatal("request_code_review must mention get_pending_events")
	}
	if desc := toolDescription(t, srv, "get_pending_events"); !strings.Contains(desc, "never blocks") {
		t.Fatal("get_pending_events must say it never blocks")
	}
}

func TestMCPGetReviewResultNotSubmitted(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
	if _, err := srv.doGetReviewResult("nonexistent"); err == nil || !strings.Contains(err.Error(), "no review") {
		t.Fatalf("expected no-review error, got %v", err)
	}
}

func TestMCPResolveFeedbackUnknown(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
	if _, err := srv.doResolveFeedback("nonexistent", "abc"); err == nil {
		t.Fatal("expected error")
	}
}

func TestMCPRunServesInitialize(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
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

func TestMCPRequestCodeReviewReturnsLastEventSeq(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	out, err := srv.doRequestCodeReview(context.Background(), repo, "working", "", "")
	if err != nil {
		t.Fatalf("request code review: %v", err)
	}
	m := out.(map[string]any)
	if _, ok := m["lastEventSeq"]; !ok {
		t.Fatal("expected lastEventSeq in request_code_review response")
	}
	if _, ok := m["sessionId"]; !ok {
		t.Fatal("expected sessionId in request_code_review response")
	}
}

func TestMCPGetPendingEventsReturnsEmpty(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	out, err := srv.doGetPendingEvents(sessionID, lastSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	if out.(map[string]any)["count"].(int) != 0 {
		t.Fatalf("expected 0 events, got %v", out)
	}
}

func TestMCPGetPendingEventsReturnsReviewSubmitted(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	postMCPJSON(t, srv, mcpScope(t, srv)+"/sessions/"+sessionID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   2,
		"body":      "Fix this",
	})
	postMCP(t, srv, mcpScope(t, srv)+"/sessions/"+sessionID+"/submit-review")

	out, err := srv.doGetPendingEvents(sessionID, lastSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	m := out.(map[string]any)
	if m["count"].(int) == 0 {
		t.Fatal("expected at least 1 event")
	}
	newSeq := m["lastSeq"].(int64)
	if newSeq <= lastSeq {
		t.Fatalf("expected lastSeq > %d, got %d", lastSeq, newSeq)
	}
	raw, _ := json.Marshal(m["events"])
	if !strings.Contains(string(raw), "review_submitted") {
		t.Fatalf("expected review_submitted event, got %s", raw)
	}
}

func TestMCPGetPendingEventsReturnsExplanationRequested(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	postMCPJSON(t, srv, mcpScope(t, srv)+"/sessions/"+sessionID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	})

	out, err := srv.doGetPendingEvents(sessionID, lastSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	m := out.(map[string]any)
	if m["count"].(int) == 0 {
		t.Fatal("expected at least 1 event")
	}
	raw, _ := json.Marshal(m["events"])
	if !strings.Contains(string(raw), "explanation_requested") {
		t.Fatalf("expected explanation_requested event, got %s", raw)
	}
}

func TestMCPSubmitExplanationRoundTrip(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	postMCPJSON(t, srv, mcpScope(t, srv)+"/sessions/"+sessionID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	})

	out, err := srv.doSubmitExplanation(sessionID, "main.go", 1, 3, "This function returns a value.")
	if err != nil {
		t.Fatalf("submit explanation: %v", err)
	}
	if out.(map[string]any)["status"] != "submitted" {
		t.Fatal("expected explanation submitted")
	}

	events, err := srv.doGetPendingEvents(sessionID, lastSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	if events.(map[string]any)["count"].(int) < 2 {
		t.Fatalf("expected 2 events, got %v", events)
	}
}

func TestMCPGetPendingEventsIncrementsSeq(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := NewMCPServer("127.0.0.1:0")
	sessionID, lastSeq := startSession(t, srv, repo)

	postMCP(t, srv, mcpScope(t, srv)+"/sessions/"+sessionID+"/submit-review")

	out1, err := srv.doGetPendingEvents(sessionID, lastSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	if out1.(map[string]any)["count"].(int) != 1 {
		t.Fatalf("expected 1 event, got %v", out1)
	}
	newSeq := out1.(map[string]any)["lastSeq"].(int64)

	out2, err := srv.doGetPendingEvents(sessionID, newSeq)
	if err != nil {
		t.Fatalf("get pending events: %v", err)
	}
	if out2.(map[string]any)["count"].(int) != 0 {
		t.Fatalf("expected 0 events after catchup, got %v", out2)
	}
}

func TestMCPSubmitExplanationFailsForUnknownSession(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
	if _, err := srv.doSubmitExplanation("nonexistent", "main.go", 1, 3, "test"); err == nil {
		t.Fatal("expected error")
	}
}

func TestMCPErrorResultHasPrefix(t *testing.T) {
	srv := NewMCPServer("127.0.0.1:0")
	res, err := srv.handleGetReviewResult(t.Context(), callRequest(t, "get_review_result", map[string]any{"sessionId": "nonexistent"}))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	text := resultText(t, res)
	if !strings.Contains(text, "Error:") {
		t.Fatalf("expected error prefix, got %s", text)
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

// mcpScope returns the project-scoped API prefix for the server's single
// MCP-registered project.
func mcpScope(t *testing.T, srv *MCPServer) string {
	t.Helper()
	projects := srv.store.ListProjects()
	if len(projects) != 1 {
		t.Fatalf("expected exactly 1 project, got %d", len(projects))
	}
	return "/api/projects/" + projects[0].ID
}

func postMCP(t *testing.T, srv *MCPServer, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	rec := httptest.NewRecorder()
	srv.httpServer.Handler().ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("POST %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
}

func postMCPJSON(t *testing.T, srv *MCPServer, path string, body any) {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.httpServer.Handler().ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("POST %s returned %d: %s", path, rec.Code, rec.Body.String())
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
