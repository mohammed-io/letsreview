package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/server"
	"github.com/mohammed-io/letsreview/internal/version"
)

// MCPServer bridges an AI agent (MCP stdio) and the local HTTP review UI.
// Transport, JSON-RPC framing and tool schemas are owned by mark3labs/mcp-go;
// this file only owns the review business logic on top of server.Store.
type MCPServer struct {
	store      *server.Store
	httpServer *server.Server
	addr       string
	mu         sync.Mutex
	started    bool
	mcpsrv     *mcpserver.MCPServer
}

func NewMCPServer(addr string) *MCPServer {
	m := &MCPServer{
		store: server.NewStore(),
		addr:  addr,
	}
	s := mcpserver.NewMCPServer(
		"letsreview",
		version.Version,
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithRecovery(),
	)
	s.AddTool(mcp.NewTool("request_code_review",
		mcp.WithDescription("Start a human code review session. Opens a browser UI for the reviewer and returns a session ID with the last event sequence (lastEventSeq). IMPORTANT: After this, periodically call get_pending_events with the sessionId and lastEventSeq to check for new events. The reviewer may ask for explanations (explanation_requested) or submit their review (review_submitted). You can call get_pending_events between responding to the user — it never blocks."),
		mcp.WithString("repoPath", mcp.Required(), mcp.Description("Absolute path to the git repository to review")),
		mcp.WithString("mode", mcp.Description("Diff mode: working tree vs HEAD, staged changes, or two refs"), mcp.Enum("working", "staged", "refs")),
		mcp.WithString("baseRef", mcp.Description("Base ref for refs mode")),
		mcp.WithString("headRef", mcp.Description("Head ref for refs mode")),
	), m.handleRequestCodeReview)
	s.AddTool(mcp.NewTool("get_pending_events",
		mcp.WithDescription("Check for new review events since the last call. Returns immediately — never blocks. Call this periodically between user interactions to detect: explanation_requested (reviewer asks about code), explanation_submitted (agent explanation saved), or review_submitted (reviewer finished). Pass afterSeq from the last event you processed (initially use lastEventSeq from request_code_review). On each call, update your afterSeq to the latest seq from the returned events."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
		mcp.WithInteger("afterSeq", mcp.Required(), mcp.Description("Last event sequence number processed. Use lastEventSeq from request_code_review initially, then update from returned events.")),
	), m.handleGetPendingEvents)
	s.AddTool(mcp.NewTool("get_review_result",
		mcp.WithDescription("Get the latest submitted review result with all comments. Call after get_pending_events returns a review_submitted event. Returns the most recent review for the session. Multiple reviews can be submitted per session. Each comment includes an `id` field — after applying a comment's change, call `resolve_feedback` with that id to mark it resolved."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
	), m.handleGetReviewResult)
	s.AddTool(mcp.NewTool("cancel_review",
		mcp.WithDescription("Cancel a pending review session."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID to cancel")),
	), m.handleCancelReview)
	s.AddTool(mcp.NewTool("resolve_feedback",
		mcp.WithDescription("Mark a feedback comment as resolved after the AI agent has applied the requested change. The comment remains visible in the web UI with a resolved indicator. Submit review only sends unresolved comments."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID")),
		mcp.WithString("commentId", mcp.Required(), mcp.Description("The ID of the comment/feedback to resolve. Use the id field from the comment object.")),
	), m.handleResolveFeedback)
	s.AddTool(mcp.NewTool("submit_explanation",
		mcp.WithDescription("Submit an explanation for specific lines of code. Call this when get_pending_events returns an explanation_requested event. The explanation will appear inline in the reviewer's browser."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID")),
		mcp.WithString("filePath", mcp.Required(), mcp.Description("File path")),
		mcp.WithInteger("startLine", mcp.Required(), mcp.Description("Start line")),
		mcp.WithInteger("endLine", mcp.Required(), mcp.Description("End line")),
		mcp.WithString("explanation", mcp.Required(), mcp.Description("The explanation text")),
	), m.handleSubmitExplanation)
	m.mcpsrv = s
	return m
}

// Run serves MCP over stdio until ctx ends or the input closes.
func (m *MCPServer) Run(ctx context.Context, stdin io.Reader, stdout io.Writer) {
	s := mcpserver.NewStdioServer(m.mcpsrv)
	if err := s.Listen(ctx, stdin, stdout); err != nil && ctx.Err() == nil {
		log.Printf("mcp: stdio server error: %v", err)
	}
}

func toolOK(text string) (*mcp.CallToolResult, error) {
	return mcp.NewToolResultText(text), nil
}

func toolErr(err error) (*mcp.CallToolResult, error) {
	return mcp.NewToolResultError(fmt.Sprintf("Error: %s", err.Error())), nil
}

func (m *MCPServer) handleRequestCodeReview(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	repoPath, err := req.RequireString("repoPath")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doRequestCodeReview(ctx, repoPath, req.GetString("mode", ""), req.GetString("baseRef", ""), req.GetString("headRef", ""))
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleGetPendingEvents(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doGetPendingEvents(sessionID, int64(req.GetInt("afterSeq", 0)))
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleGetReviewResult(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doGetReviewResult(sessionID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleCancelReview(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(m.doCancelReview(sessionID)))
}

func (m *MCPServer) handleResolveFeedback(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	commentID, err := req.RequireString("commentId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doResolveFeedback(sessionID, commentID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleSubmitExplanation(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	filePath, err := req.RequireString("filePath")
	if err != nil {
		return toolErr(err)
	}
	explanation, err := req.RequireString("explanation")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doSubmitExplanation(sessionID, filePath, req.GetInt("startLine", 0), req.GetInt("endLine", 0), explanation)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) ensureHTTPServer(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.started {
		return nil
	}

	static, err := server.WebStaticFS()
	if err != nil {
		return fmt.Errorf("load static files: %w", err)
	}

	m.httpServer = server.NewWithStore(m.store, static)
	listener, err := net.Listen("tcp", m.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", m.addr, err)
	}
	m.addr = listener.Addr().String()

	go func() {
		if err := m.httpServer.Serve(listener); err != nil {
			log.Printf("mcp: http server error: %v", err)
		}
	}()

	m.started = true
	return nil
}

func (m *MCPServer) doRequestCodeReview(ctx context.Context, repoPath, mode, baseRef, headRef string) (any, error) {
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, fmt.Errorf("resolve path: %w", err)
	}

	project, err := server.NewProject(absRepo)
	if err != nil {
		return nil, fmt.Errorf("invalid repo: %w", err)
	}

	m.store.RegisterProject(project)

	if err := m.ensureHTTPServer(ctx); err != nil {
		return nil, err
	}

	diffMode := gitdiff.Mode(mode)
	if diffMode == "" {
		diffMode = gitdiff.ModeWorking
	}
	diffReq := gitdiff.Request{Mode: diffMode, BaseRef: baseRef, HeadRef: headRef}

	session, err := m.httpServer.CreateSessionForProject(ctx, project.ID, diffReq)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	// Hash route keeps the URL shareable and project-explicit; the session
	// ID travels in the tool result for the agent.
	url := fmt.Sprintf("http://%s/#/project/%s/overview", m.addr, project.ID)
	openBrowser(url)
	lastSeq := m.store.LastEventSeq()
	return map[string]any{
		"sessionId":    session.ID,
		"url":          url,
		"projectID":    project.ID,
		"files":        len(session.Files),
		"summary":      session.Summary,
		"lastEventSeq": lastSeq,
	}, nil
}

func (m *MCPServer) doGetPendingEvents(sessionID string, afterSeq int64) (any, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("sessionId is required")
	}
	if m.store.FindProjectForSession(sessionID) == "" {
		return nil, fmt.Errorf("session %s not found", sessionID)
	}

	events := m.store.GetEventsAfter(sessionID, afterSeq)
	if events == nil {
		events = []server.ReviewEvent{}
	}

	lastSeq := afterSeq
	for _, e := range events {
		if e.Seq > lastSeq {
			lastSeq = e.Seq
		}
	}

	return map[string]any{
		"sessionId": sessionID,
		"events":    events,
		"count":     len(events),
		"lastSeq":   lastSeq,
	}, nil
}

func (m *MCPServer) doGetReviewResult(sessionID string) (any, error) {
	events := m.store.GetEventsAfter(sessionID, 0)
	var latest *server.SubmittedReview
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "review_submitted" && events[i].Review != nil {
			latest = events[i].Review
			break
		}
	}
	if latest == nil {
		return nil, fmt.Errorf("no review submitted yet for session %s", sessionID)
	}
	return latest, nil
}

func (m *MCPServer) doCancelReview(sessionID string) any {
	return map[string]string{"status": "cancelled", "sessionId": sessionID}
}

func (m *MCPServer) doResolveFeedback(sessionID, commentID string) (any, error) {
	projectID := m.store.FindProjectForSession(sessionID)
	if projectID == "" {
		return nil, fmt.Errorf("session %s not found", sessionID)
	}

	if !m.store.ResolveFeedback(projectID, sessionID, commentID) {
		return nil, fmt.Errorf("comment %s not found in session %s", commentID, sessionID)
	}

	return map[string]string{"status": "resolved", "sessionId": sessionID, "commentId": commentID}, nil
}

func (m *MCPServer) doSubmitExplanation(sessionID, filePath string, startLine, endLine int, explanation string) (any, error) {
	projectID := m.store.FindProjectForSession(sessionID)
	if projectID == "" {
		return nil, fmt.Errorf("session %s not found", sessionID)
	}

	expl := server.Explanation{
		ID:        generateID(),
		FilePath:  filePath,
		StartLine: startLine,
		EndLine:   endLine,
		Body:      explanation,
		CreatedAt: time.Now().UTC(),
	}

	m.store.AddExplanation(projectID, sessionID, expl)
	m.store.PublishReviewEvent(server.ReviewEvent{
		Type:        "explanation_submitted",
		ProjectID:   projectID,
		SessionID:   sessionID,
		Explanation: &expl,
	})
	return map[string]any{"status": "submitted", "sessionId": sessionID, "explanationId": expl.ID}, nil
}

func generateID() string {
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(bytes[:])
}

func toJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Sprintf("error: %v", err)
	}
	return string(b)
}

var openBrowser = func(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	cmd.Start()
}
