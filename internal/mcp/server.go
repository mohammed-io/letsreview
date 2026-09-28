package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/mohammed-io/letsreview/internal/config"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/server"
	"github.com/mohammed-io/letsreview/internal/version"
)

// heartbeatInterval matches the CLI keepalive cadence; the server's stale
// reaper expires unpinned projects after ~45s of silence.
const heartbeatInterval = 10 * time.Second

// MCPServer bridges an AI agent (MCP stdio) and the local HTTP review UI.
// Transport, JSON-RPC framing and tool schemas are owned by mark3labs/mcp-go;
// this file owns the review business logic. Every tool talks to the owning
// HTTP server over its API — the SQLite database is opened only by a server
// process (single-writer discipline): when the configured address already
// serves the root CLI's server the MCP server joins it as a pure HTTP
// client, otherwise it starts an embedded server that owns this process's
// database.
type MCPServer struct {
	addr   string
	client *http.Client
	// dbPath pins the embedded-owner database (NewMCPServerWithDB). Empty
	// means the process-private throwaway store — the test/embedding
	// default. The embedded server is kept for introspection (tests assert
	// which file backs it).
	dbPath   string
	embedded *server.Server

	mu      sync.Mutex
	started bool
	joined  bool

	// hbActive deduplicates heartbeat loops: projects registered through
	// POST /api/projects are active rows (the CLI flow), so they need the
	// same keepalive a CLI process runs for its repos.
	hbMu     sync.Mutex
	hbActive map[string]bool

	mcpsrv *mcpserver.MCPServer
}

// NewMCPServer builds the MCP server; its embedded mode (when no root
// server is listening) backs onto a process-private throwaway database —
// the right default for tests and library embedding. The `letsreview mcp`
// command uses NewMCPServerWithDB to share the user's real review database.
func NewMCPServer(addr string) *MCPServer {
	return newMCPServer(addr, "")
}

// NewMCPServerWithDB pins the embedded-owner database path: --db flag >
// config [db].path, resolved by the caller (an empty path falls through
// the store's own env/default tiers). Join-vs-own behavior is unchanged;
// only the owner's database file differs.
func NewMCPServerWithDB(addr, dbPath string) *MCPServer {
	return newMCPServer(addr, dbPath)
}

func newMCPServer(addr, dbPath string) *MCPServer {
	m := &MCPServer{
		addr:     addr,
		dbPath:   dbPath,
		hbActive: map[string]bool{},
	}
	s := mcpserver.NewMCPServer(
		"letsreview",
		version.Version,
		mcpserver.WithToolCapabilities(true),
		mcpserver.WithRecovery(),
	)
	s.AddTool(mcp.NewTool("request_code_review",
		mcp.WithDescription("Start a human code review session. Opens a browser UI for the reviewer and returns a session ID with the last event sequence (lastEventSeq). Choose the agent harness with harness (and optionally model); if you omit harness, the repo's .letsreview/config.toml and the global config decide. When neither configures a harness, the tool returns a normal result with status=needs_input, a question, and the available options — relay the question to the user, then call request_code_review again with their chosen harness. Every start echoes what will run: status=started with harness, model, and per-pass passes. An unknown harness is rejected with the supported list (agy, codex, opencode). IMPORTANT: After starting, periodically call get_pending_events with the sessionId and lastEventSeq to check for new events. The reviewer may ask for explanations (explanation_requested) or submit their review (review_submitted). You can call get_pending_events between responding to the user — it never blocks."),
		mcp.WithString("repoPath", mcp.Required(), mcp.Description("Absolute path to the git repository to review")),
		mcp.WithString("mode", mcp.Description("Diff mode: working tree vs HEAD, staged changes, or two refs"), mcp.Enum("working", "staged", "refs")),
		mcp.WithString("baseRef", mcp.Description("Base ref for refs mode")),
		mcp.WithString("headRef", mcp.Description("Head ref for refs mode")),
		mcp.WithString("harness", mcp.Description("Agent harness that runs the review passes: agy, codex, or opencode. Overrides the project/global config; omit to use the configured value, or to receive a needs_input question when nothing is configured"), mcp.Enum("agy", "codex", "opencode")),
		mcp.WithString("model", mcp.Description("Model id passed to the harness. Overrides the project/global config; empty falls back to the configured model, then the harness default (gemini-3.8-flash-low)")),
	), m.handleRequestCodeReview)
	s.AddTool(mcp.NewTool("get_pending_events",
		mcp.WithDescription("Check for new review events since the last call. Returns immediately — never blocks. Call this periodically between user interactions to detect: explanation_requested (reviewer asks about code), explanation_submitted (agent explanation saved), or review_submitted (reviewer finished). Pass afterSeq from the last event you processed (initially use lastEventSeq from request_code_review). On each call, update your afterSeq to the latest seq from the returned events."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
		mcp.WithInteger("afterSeq", mcp.Required(), mcp.Description("Last event sequence number processed. Use lastEventSeq from request_code_review initially, then update from returned events.")),
	), m.handleGetPendingEvents)
	s.AddTool(mcp.NewTool("get_review_result",
		mcp.WithDescription("Get the latest submitted review result with all comments. Call after get_pending_events returns a review_submitted event. Returns the most recent review for the session. Multiple reviews can be submitted per session. Each comment includes an `id` field — after applying a comment's change, call `resolve_feedback` with that id to mark it resolved. The result also carries staleness: stale=true with staleReason \"diff_changed\" (the diff changed since this review) or \"superseded\" (a newer review exists for this project). When stale, relay the `warning` field to the user and confirm before editing code against this review."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
	), m.handleGetReviewResult)
	s.AddTool(mcp.NewTool("cancel_review",
		mcp.WithDescription("Cancel a review session. Deletes the session on the server — its events, explanation requests, and explanations disappear; reviewer comment history survives, detached from the session. Use when a session was started by mistake or the reviewer abandoned it. Unknown sessions return an error."),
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
	s.AddTool(mcp.NewTool("get_feedback",
		mcp.WithDescription("Fetch the reviewer comments that were sent to you and are still unresolved. The reviewer gates comments from the web UI (\"Send to agent\"); comments they never sent are invisible here. Each comment carries file/line anchors, the body, and a status: fresh (the anchor matches the session's diff) or stale (the diff changed or a newer session exists — re-check the code around the anchor before editing). The response also carries a session-level staleness block — staleness (fresh|diff_changed|superseded), stale with staleReason, and a `warning` to relay verbatim to the user when stale — plus the session's summary for context. Call this after get_pending_events reports a feedback_sent event, or whenever the reviewer says they sent comments. After applying a comment's change, close it with mark_feedback_applied."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
	), m.handleGetFeedback)
	s.AddTool(mcp.NewTool("mark_feedback_applied",
		mcp.WithDescription("Close a comment after you applied the requested change. Resolves the comment (same effect as resolve_feedback) and records your note so the reviewer sees \"applied by agent: <note>\" in the UI feed. Only comments the reviewer actually sent to you (visible via get_feedback) can be closed: unknown or unsent comments are rejected with an error. The optional note is one line describing what you changed."),
		mcp.WithString("sessionId", mcp.Required(), mcp.Description("Session ID from request_code_review")),
		mcp.WithString("commentId", mcp.Required(), mcp.Description("The id field of the comment from get_feedback")),
		mcp.WithString("note", mcp.Description("One line describing the applied change, shown to the reviewer as 'applied by agent: <note>'. Optional.")),
	), m.handleMarkFeedbackApplied)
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
	out, err := m.doRequestCodeReview(ctx, repoPath,
		req.GetString("mode", ""), req.GetString("baseRef", ""), req.GetString("headRef", ""),
		req.GetString("harness", ""), req.GetString("model", ""))
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleGetPendingEvents(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doGetPendingEvents(ctx, sessionID, int64(req.GetInt("afterSeq", 0)))
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleGetReviewResult(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doGetReviewResult(ctx, sessionID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleCancelReview(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doCancelReview(ctx, sessionID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleResolveFeedback(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	commentID, err := req.RequireString("commentId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doResolveFeedback(ctx, sessionID, commentID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleSubmitExplanation(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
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
	out, err := m.doSubmitExplanation(ctx, sessionID, filePath, req.GetInt("startLine", 0), req.GetInt("endLine", 0), explanation)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleGetFeedback(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doGetFeedback(ctx, sessionID)
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

func (m *MCPServer) handleMarkFeedbackApplied(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	sessionID, err := req.RequireString("sessionId")
	if err != nil {
		return toolErr(err)
	}
	commentID, err := req.RequireString("commentId")
	if err != nil {
		return toolErr(err)
	}
	out, err := m.doMarkFeedbackApplied(ctx, sessionID, commentID, req.GetString("note", ""))
	if err != nil {
		return toolErr(err)
	}
	return toolOK(toJSON(out))
}

// connect wires the tool calls to their HTTP backend, exactly once. When
// something already listens on the configured address the MCP server joins
// that letsreview server (the root CLI's) as a pure HTTP client; otherwise
// it starts an embedded server on the address, which then owns this
// process's database.
func (m *MCPServer) connect() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return nil
	}

	if serverListening(m.addr) {
		if !healthyLetsreviewServer(m.addr) {
			return fmt.Errorf("address %s is in use by a non-letsreview server", m.addr)
		}
		m.joined = true
	} else {
		static, err := server.WebStaticFS()
		if err != nil {
			return fmt.Errorf("load static files: %w", err)
		}
		var embedded *server.Server
		if m.dbPath != "" {
			// Owner with a resolved database (NewMCPServerWithDB): share the
			// user's real review database; a failed open is fatal, never a
			// silent throwaway fallback.
			st, err := server.NewStoreAtPath(m.dbPath)
			if err != nil {
				return err
			}
			embedded = server.NewWithStore(st, static)
		} else {
			// NewStore gives the embedded server its own throwaway database
			// file: this process is the only writer, and nothing outlives it.
			embedded = server.NewWithStore(server.NewStore(), static)
		}
		m.embedded = embedded
		listener, err := net.Listen("tcp", m.addr)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", m.addr, err)
		}
		m.addr = listener.Addr().String()
		go func() {
			if err := embedded.Serve(listener); err != nil {
				log.Printf("mcp: embedded http server error: %v", err)
			}
		}()
	}

	m.client = &http.Client{}
	m.started = true
	return nil
}

// httpAddr returns the resolved backend address (the embedded listener may
// have picked an ephemeral port).
func (m *MCPServer) httpAddr() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addr
}

// embeddedStore exposes the embedded owner's store (nil until connect()
// started one) so tests can assert which database file backs it.
func (m *MCPServer) embeddedStore() *server.Store {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.embedded == nil {
		return nil
	}
	return m.embedded.Store()
}

// serverListening reports whether any TCP peer accepts on addr.
func serverListening(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// healthyLetsreviewServer probes /api/health so a foreign listener on the
// address fails fast with a clear error instead of confusing tool failures
// later.
func healthyLetsreviewServer(addr string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + "/api/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

// apiError carries the HTTP status of a failed API call so callers can
// distinguish "not found" (a clean tool error) from transport failures.
type apiError struct {
	status int
	detail string
}

func (e *apiError) Error() string {
	if e.detail != "" {
		return e.detail
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

func isNotFound(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.status == http.StatusNotFound
}

// api performs one JSON call against the owning review server.
func (m *MCPServer) api(ctx context.Context, method, path string, body, out any) error {
	if err := m.connect(); err != nil {
		return err
	}
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+m.httpAddr()+path, payload)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		apiErr := &apiError{status: resp.StatusCode}
		var problem struct {
			Error string `json:"error"`
		}
		if json.NewDecoder(resp.Body).Decode(&problem) == nil && problem.Error != "" {
			apiErr.detail = problem.Error
		}
		return apiErr
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

// findSessionProject resolves a session's owning project through the API.
// The mapping is server state — the MCP server keeps no local mirror of
// sessions or feedback. Projects are few on a local server, so probing the
// session endpoint per project is cheap and always correct, including for
// sessions this process did not create.
func (m *MCPServer) findSessionProject(ctx context.Context, sessionID string) (string, error) {
	var projects []server.Project
	if err := m.api(ctx, http.MethodGet, "/api/projects", nil, &projects); err != nil {
		return "", err
	}
	for _, project := range projects {
		var session server.Session
		err := m.api(ctx, http.MethodGet, fmt.Sprintf("/api/projects/%s/sessions/%s", project.ID, sessionID), nil, &session)
		if err == nil {
			return project.ID, nil
		}
		if !isNotFound(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("session %s not found", sessionID)
}

// sessionEvents fetches one session's events with seq > afterSeq from the
// server's event log — the same rows the UI's replay reads.
func (m *MCPServer) sessionEvents(ctx context.Context, projectID, sessionID string, afterSeq int64) ([]server.ReviewEvent, error) {
	var events []server.ReviewEvent
	path := fmt.Sprintf("/api/projects/%s/sessions/%s/events?after=%d", projectID, sessionID, afterSeq)
	if err := m.api(ctx, http.MethodGet, path, nil, &events); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		return nil, err
	}
	if events == nil {
		events = []server.ReviewEvent{}
	}
	return events, nil
}

// sessionEventHead returns the session's newest event seq (0 when it has
// none): the afterSeq cursor a new review request starts polling from.
func (m *MCPServer) sessionEventHead(ctx context.Context, projectID, sessionID string) (int64, error) {
	events, err := m.sessionEvents(ctx, projectID, sessionID, 0)
	if err != nil {
		return 0, err
	}
	var head int64
	for _, event := range events {
		if event.Seq > head {
			head = event.Seq
		}
	}
	return head, nil
}

func (m *MCPServer) doRequestCodeReview(ctx context.Context, repoPath, mode, baseRef, headRef, harnessParam, modelParam string) (any, error) {
	// Clarify before any side effect: with neither an explicit harness
	// parameter nor a configured one, ask instead of registering the
	// project or creating a session. A malformed config file is still a
	// hard error — never a silent fallback.
	cfg, err := config.Load(repoPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if harnessParam == "" && configLayersHarness(cfg.Harness) == "" {
		return needsInputResult(), nil
	}
	plan, err := resolveHarnessPlan(cfg.Harness, harnessParam, modelParam)
	if err != nil {
		return nil, err
	}

	var project server.Project
	if err := m.api(ctx, http.MethodPost, "/api/projects", map[string]string{"repoPath": repoPath}, &project); err != nil {
		return nil, fmt.Errorf("register project: %w", err)
	}
	// Registered through the same endpoint the root CLI uses, so the
	// project is an active row that expires without keepalives: run the
	// CLI's heartbeat loop for as long as this process lives.
	m.startHeartbeat(project.ID)

	if mode == "" {
		mode = string(gitdiff.ModeWorking)
	}
	var session server.Session
	body := gitdiff.Request{Mode: gitdiff.Mode(mode), BaseRef: baseRef, HeadRef: headRef}
	if err := m.api(ctx, http.MethodPost, fmt.Sprintf("/api/projects/%s/sessions", project.ID), body, &session); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	lastSeq, err := m.sessionEventHead(ctx, project.ID, session.ID)
	if err != nil {
		return nil, fmt.Errorf("read event head: %w", err)
	}

	// Hash route keeps the URL shareable and project-explicit; the session
	// ID travels in the tool result for the agent.
	url := fmt.Sprintf("http://%s/#/project/%s/overview", m.httpAddr(), project.ID)
	openBrowser(url)
	// status=started always echoes the harness decision — the layers pass
	// on top, every pass in passes[] — so the calling agent can state what
	// runs ("Running your review with agy (gemini-3.8-flash-low)").
	return map[string]any{
		"status":       "started",
		"sessionId":    session.ID,
		"url":          url,
		"projectID":    project.ID,
		"files":        len(session.Files),
		"summary":      session.Summary,
		"lastEventSeq": lastSeq,
		"harness":      plan.Harness,
		"model":        plan.Model,
		"passes":       plan.Passes,
	}, nil
}

func (m *MCPServer) doGetPendingEvents(ctx context.Context, sessionID string, afterSeq int64) (any, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("sessionId is required")
	}
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	events, err := m.sessionEvents(ctx, projectID, sessionID, afterSeq)
	if err != nil {
		return nil, err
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

func (m *MCPServer) doGetReviewResult(ctx context.Context, sessionID string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	events, err := m.sessionEvents(ctx, projectID, sessionID, 0)
	if err != nil {
		return nil, err
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "review_submitted" && events[i].Review != nil {
			staleness, err := m.sessionStaleness(ctx, projectID, sessionID)
			if err != nil {
				return nil, err
			}
			stale, reason := staleVerdict(staleness)
			return ReviewResultPayload{
				SubmittedReview: events[i].Review,
				Stale:           stale,
				StaleReason:     reason,
				Warning:         staleWarning(reason),
			}, nil
		}
	}
	return nil, fmt.Errorf("no review submitted yet for session %s", sessionID)
}

// doCancelReview cancels a session through the owning server's DELETE
// session endpoint: the session row, its events, explanations, and
// explanation requests are deleted; reviewer comment history survives
// (detached, session linkage NULLed). The MCP layer owns no session
// state — the server is the single source of truth.
func (m *MCPServer) doCancelReview(ctx context.Context, sessionID string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/projects/%s/sessions/%s", projectID, sessionID)
	if err := m.api(ctx, http.MethodDelete, path, nil, nil); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		return nil, err
	}
	return map[string]string{"status": "cancelled", "sessionId": sessionID}, nil
}

func (m *MCPServer) doResolveFeedback(ctx context.Context, sessionID, commentID string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/%s/resolve", projectID, sessionID, commentID)
	if err := m.api(ctx, http.MethodPatch, path, nil, nil); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("comment %s not found in session %s", commentID, sessionID)
		}
		return nil, err
	}
	return map[string]string{"status": "resolved", "sessionId": sessionID, "commentId": commentID}, nil
}

func (m *MCPServer) doSubmitExplanation(ctx context.Context, sessionID, filePath string, startLine, endLine int, explanation string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	var created server.Explanation
	body := map[string]any{"filePath": filePath, "startLine": startLine, "endLine": endLine, "body": explanation}
	path := fmt.Sprintf("/api/projects/%s/sessions/%s/explanations", projectID, sessionID)
	if err := m.api(ctx, http.MethodPost, path, body, &created); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		return nil, err
	}
	return map[string]any{"status": "submitted", "sessionId": sessionID, "explanationId": created.ID}, nil
}

// ReviewResultPayload is get_review_result's response: the submitted
// review's fields at the top level plus the session's staleness block —
// stale sessions carry a verbatim warning the calling agent can relay.
type ReviewResultPayload struct {
	*server.SubmittedReview
	Stale       bool   `json:"stale"`
	StaleReason string `json:"staleReason"`
	Warning     string `json:"warning,omitempty"`
}

// FeedbackPayload is get_feedback's response: the server's pending
// feedback (gated comments with per-comment status, session verdict,
// summary) plus the same staleness block.
type FeedbackPayload struct {
	server.PendingFeedback
	Stale       bool   `json:"stale"`
	StaleReason string `json:"staleReason"`
	Warning     string `json:"warning,omitempty"`
}

// staleVerdict maps the server's staleness verdict to the
// {stale, staleReason} pair: fresh becomes (false, ""), anything else is
// stale with the reason passed through untouched. The MCP layer owns no
// staleness rules — StalenessFor on the server is the single source of
// truth, so MCP payloads and the UI badge can never disagree.
func staleVerdict(staleness string) (bool, string) {
	switch staleness {
	case server.StalenessDiffChanged:
		return true, server.StalenessDiffChanged
	case server.StalenessSuperseded:
		return true, server.StalenessSuperseded
	default:
		return false, ""
	}
}

// staleWarning is the fixed hint a stale payload carries, phrased so the
// calling agent can relay it verbatim instead of improvising a warning.
func staleWarning(reason string) string {
	switch reason {
	case server.StalenessDiffChanged:
		return "This review is stale (diff changed since review) — confirm with the user before editing code against it."
	case server.StalenessSuperseded:
		return "This review is stale (a newer review exists for this project) — confirm with the user before editing code against it."
	default:
		return ""
	}
}

// sessionStaleness reads the session's staleness verdict from the
// feedback pending endpoint — the same server-computed verdict
// (StalenessFor) the UI badge and get_feedback surface.
func (m *MCPServer) sessionStaleness(ctx context.Context, projectID, sessionID string) (string, error) {
	path := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/pending", projectID, sessionID)
	var pending server.PendingFeedback
	if err := m.api(ctx, http.MethodGet, path, nil, &pending); err != nil {
		if isNotFound(err) {
			return "", fmt.Errorf("session %s not found", sessionID)
		}
		return "", err
	}
	return pending.Staleness, nil
}

// doGetFeedback reads the session's gated feedback queue: only comments
// the reviewer sent (sent_at set) and has not resolved since. Staleness
// and per-comment status are computed server-side (StalenessFor) and
// passed through unchanged — the MCP layer owns no staleness rules; it
// only restates the session verdict as the machine-readable
// {stale, staleReason, warning} block.
func (m *MCPServer) doGetFeedback(ctx context.Context, sessionID string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	path := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/pending", projectID, sessionID)
	var pending server.PendingFeedback
	if err := m.api(ctx, http.MethodGet, path, nil, &pending); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		return nil, err
	}
	stale, reason := staleVerdict(pending.Staleness)
	return FeedbackPayload{
		PendingFeedback: pending,
		Stale:           stale,
		StaleReason:     reason,
		Warning:         staleWarning(reason),
	}, nil
}

// doMarkFeedbackApplied closes one gated comment: the gate is checked
// first (only comments the reviewer sent, still unresolved, may be closed
// by the agent), the comment is resolved via the existing resolve
// endpoint, and the note is recorded as a feedback_applied event the UI
// renders under the comment.
func (m *MCPServer) doMarkFeedbackApplied(ctx context.Context, sessionID, commentID, note string) (any, error) {
	projectID, err := m.findSessionProject(ctx, sessionID)
	if err != nil {
		return nil, err
	}

	pendingPath := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/pending", projectID, sessionID)
	var pending server.PendingFeedback
	if err := m.api(ctx, http.MethodGet, pendingPath, nil, &pending); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("session %s not found", sessionID)
		}
		return nil, err
	}
	gated := false
	for _, comment := range pending.Comments {
		if comment.ID == commentID {
			gated = true
			break
		}
	}
	if !gated {
		return nil, fmt.Errorf("comment %s has not been sent to you (or is already resolved) in session %s", commentID, sessionID)
	}

	resolvePath := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/%s/resolve", projectID, sessionID, commentID)
	if err := m.api(ctx, http.MethodPatch, resolvePath, nil, nil); err != nil {
		if isNotFound(err) {
			return nil, fmt.Errorf("comment %s not found in session %s", commentID, sessionID)
		}
		return nil, err
	}
	appliedPath := fmt.Sprintf("/api/projects/%s/sessions/%s/feedback/%s/applied", projectID, sessionID, commentID)
	if err := m.api(ctx, http.MethodPost, appliedPath, map[string]string{"note": note}, nil); err != nil {
		return nil, fmt.Errorf("comment %s resolved, but recording the note failed: %w", commentID, err)
	}
	return map[string]string{"status": "applied", "sessionId": sessionID, "commentId": commentID}, nil
}

// startHeartbeat keeps a registered project alive for as long as this
// process runs — the same loop the root CLI runs for repos it registers.
// A 404 means the project was closed from the UI; the loop stops like the
// CLI process does on its heartbeat 404.
func (m *MCPServer) startHeartbeat(projectID string) {
	m.hbMu.Lock()
	defer m.hbMu.Unlock()
	if m.hbActive[projectID] {
		return
	}
	m.hbActive[projectID] = true
	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for range ticker.C {
			err := m.api(context.Background(), http.MethodPost, "/api/projects/"+projectID+"/heartbeat", nil, nil)
			if isNotFound(err) {
				m.hbMu.Lock()
				delete(m.hbActive, projectID)
				m.hbMu.Unlock()
				return
			}
		}
	}()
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
