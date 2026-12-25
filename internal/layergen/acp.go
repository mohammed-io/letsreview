package layergen

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mohammed-io/letsreview/internal/sandbox"
)

// ACP (Agent Client Protocol) runner: every harness is launched through its
// ACP adapter instead of CLI-specific prompt transport flags. The client
// speaks line-delimited JSON-RPC 2.0 over stdio, creates one session in the
// run workspace, sends the rendered prompt, streams agent message chunks
// back to the pass log, and returns the concatenated answer text for the
// existing JSON parsers.

type acpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type acpMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpCallResult struct {
	msg *acpMessage
	err error
}

type acpConn struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	dec    *json.Decoder
	root   string
	sink   io.Writer
	stderr *limitedBuffer

	writeMu sync.Mutex
	nextID  int

	pendingMu sync.Mutex
	pending   map[int]chan acpCallResult

	textMu sync.Mutex
	text   strings.Builder

	waitCh chan error
	once   sync.Once
}

func acpCommand(c RunnerConfig) (string, []string, error) {
	bin := c.Bin
	base := strings.ToLower(filepath.Base(bin))
	switch {
	case strings.Contains(base, "opencode"):
		return bin, []string{"acp"}, nil
	case strings.Contains(base, "agy"):
		return bin, []string{"acp", "--sandbox"}, nil
	case strings.Contains(base, "claude"):
		if strings.Contains(base, "claude-code-acp") {
			return bin, nil, nil
		}
		if path, err := exec.LookPath("claude-code-acp"); err == nil {
			return path, nil, nil
		}
		if dir := filepath.Dir(bin); dir != "." && dir != "" {
			candidate := filepath.Join(dir, "claude-code-acp")
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil, nil
			}
		}
		return "", nil, fmt.Errorf("harness claude requires the claude-code-acp ACP adapter on PATH — install it with `npm install -g @agentclientprotocol/claude-code-acp` and authenticate Claude Code, then retry")
	case strings.Contains(base, "codex"):
		if strings.Contains(base, "codex-acp") {
			return bin, nil, nil
		}
		// Codex itself has no ACP subcommand; the Zed codex-acp adapter
		// wraps the same Codex CLI and uses the shared auth/config.
		if path, err := exec.LookPath("codex-acp"); err == nil {
			return path, nil, nil
		}
		if dir := filepath.Dir(bin); dir != "." && dir != "" {
			candidate := filepath.Join(dir, "codex-acp")
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate, nil, nil
			}
		}
		return "", nil, fmt.Errorf("harness codex requires the codex-acp ACP adapter on PATH (install @zed-industries/codex-acp)")
	default:
		return "", nil, fmt.Errorf("harness %q has no ACP adapter", bin)
	}
}

// runACP launches the harness's ACP server, runs one prompt turn, and
// returns the concatenated agent answer text.
func (c RunnerConfig) runACP(ctx context.Context, prompt string) (string, error) {
	c = c.withDefaults()
	caps, err := harnessCaps(c.Bin)
	if err != nil {
		return "", err
	}
	if err := rejectRepoRelativeBin(c.Bin, c.RepoPath); err != nil {
		return "", err
	}
	bin, args, err := acpCommand(c)
	if err != nil {
		return "", err
	}
	if err := rejectRepoRelativeBin(bin, c.RepoPath); err != nil {
		return "", err
	}
	runDir := filepath.Dir(c.WorkspaceDir)
	if runDir == "" || runDir == "." {
		return "", errors.New("runner workspace dir is unset")
	}
	absRoot, err := filepath.Abs(runDir)
	if err != nil {
		return "", fmt.Errorf("resolve run dir: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, c.Timeout+10*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = absRoot
	sys := &syscall.SysProcAttr{}
	setProcessGroup(sys)
	cmd.SysProcAttr = sys
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return terminateProcessGroup(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", fmt.Errorf("%s: open stdin: %w", bin, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("%s: open stdout: %w", bin, err)
	}
	stderr := &limitedBuffer{limit: maxStderrBytes}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("%s: %w", bin, err)
	}
	conn := &acpConn{
		cmd:     cmd,
		stdin:   stdin,
		dec:     json.NewDecoder(bufio.NewReaderSize(stdout, 64<<10)),
		root:    absRoot,
		sink:    c.sink,
		stderr:  stderr,
		pending: map[int]chan acpCallResult{},
		waitCh:  make(chan error, 1),
	}
	go func() { conn.waitCh <- cmd.Wait() }()
	go conn.readLoop()

	stop := func() {
		conn.stop()
	}
	defer stop()

	// Initialize with read-only filesystem access scoped by the client.
	initRaw, err := conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs": map[string]any{"readTextFile": true, "writeTextFile": false},
		},
		"clientInfo": map[string]any{"name": "letsreview", "version": "1.0.0"},
	})
	if err != nil {
		return "", fmt.Errorf("%s ACP initialize: %w%s", caps.Name, err, conn.errTail())
	}
	var initRes struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := json.Unmarshal(initRaw, &initRes); err == nil && initRes.ProtocolVersion != 0 && initRes.ProtocolVersion != 1 {
		return "", fmt.Errorf("%s ACP protocol version %d unsupported", caps.Name, initRes.ProtocolVersion)
	}

	newRaw, err := conn.call(ctx, "session/new", map[string]any{
		"cwd":        absRoot,
		"mcpServers": []any{},
	})
	if err != nil {
		return "", fmt.Errorf("%s ACP session/new: %w%s", caps.Name, err, conn.errTail())
	}
	var session acpSession
	if err := json.Unmarshal(newRaw, &session); err != nil {
		return "", fmt.Errorf("%s ACP session/new response: %w", caps.Name, err)
	}
	if session.SessionID == "" {
		return "", fmt.Errorf("%s ACP session/new returned no sessionId", caps.Name)
	}
	if err := conn.configureSession(ctx, caps.Name, c.Model, c.Reasoning, session); err != nil {
		return "", fmt.Errorf("%s ACP configure: %w", caps.Name, err)
	}

	promptRaw, err := conn.call(ctx, "session/prompt", map[string]any{
		"sessionId": session.SessionID,
		"prompt": []map[string]any{{
			"type": "text",
			"text": prompt,
		}},
	})
	if err != nil {
		return "", fmt.Errorf("%s ACP session/prompt: %w%s", caps.Name, err, conn.errTail())
	}
	var promptRes struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(promptRaw, &promptRes)
	if promptRes.StopReason != "" && promptRes.StopReason != "end_turn" {
		return "", fmt.Errorf("%s ACP prompt stopped: %s", caps.Name, promptRes.StopReason)
	}
	conn.textMu.Lock()
	out := conn.text.String()
	conn.textMu.Unlock()
	if out == "" {
		return "", fmt.Errorf("%s ACP returned no agent message%s", caps.Name, conn.errTail())
	}
	return out, nil
}

type acpSession struct {
	SessionID     string            `json:"sessionId"`
	ConfigOptions []acpConfigOption `json:"configOptions"`
	Models        *acpModelState    `json:"models"`
	Modes         *acpSessionModes  `json:"modes"`
}

type acpModelState struct {
	CurrentModelID string `json:"currentModelId"`
}

type acpSessionModes struct {
	CurrentModeID string `json:"currentModeId"`
}

type acpConfigOption struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Category     string `json:"category"`
	Type         string `json:"type"`
	CurrentValue any    `json:"currentValue"`
}

func (c *acpConn) configureSession(ctx context.Context, harness, rawModel, rawEffort string, s acpSession) error {
	model := strings.TrimSpace(rawModel)
	effort := strings.TrimSpace(rawEffort)
	if harness == sandbox.HarnessOpencode {
		if i := strings.LastIndex(model, "#"); i >= 0 {
			if effort == "" {
				effort = model[i+1:]
			}
			model = model[:i]
		}
	}
	findOpt := func(ids []string, category string) *acpConfigOption {
		for i := range s.ConfigOptions {
			o := &s.ConfigOptions[i]
			if category != "" && strings.EqualFold(o.Category, category) {
				return o
			}
			for _, id := range ids {
				if strings.EqualFold(o.ID, id) {
					return o
				}
			}
		}
		return nil
	}
	set := func(opt *acpConfigOption, value string) error {
		_, err := c.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": s.SessionID,
			"configId":  opt.ID,
			"value":     value,
		})
		return err
	}
	if model != "" {
		opt := findOpt([]string{"model"}, "model")
		if opt == nil {
			return fmt.Errorf("harness %s advertises no model config option", harness)
		}
		if err := set(opt, model); err != nil {
			// agy accepts the full model id (including its effort suffix) as
			// a model value and updates thought_level itself; if a future
			// build rejects the suffix, fall back to splitting it.
			if harness == sandbox.HarnessAgy {
				base, suffix := splitModelEffort(model)
				if suffix != "" && base != "" {
					if err2 := set(opt, base); err2 == nil {
						if effort == "" {
							effort = suffix
						}
					} else {
						return err
					}
				} else {
					return err
				}
			} else {
				return err
			}
		}
	}
	if effort != "" {
		opt := findOpt([]string{"effort", "reasoning", "reasoning_effort", "thought_level"}, "thought_level")
		if opt == nil {
			for i := range s.ConfigOptions {
				id := strings.ToLower(s.ConfigOptions[i].ID)
				if strings.Contains(id, "effort") || strings.Contains(id, "reason") || strings.Contains(id, "thought") {
					opt = &s.ConfigOptions[i]
					break
				}
			}
		}
		if opt != nil {
			if err := set(opt, effort); err != nil {
				// Some agents infer effort from the model id and reject a
				// separate effort selector; treat a mismatch as non-fatal
				// only when the model itself succeeded.
				return fmt.Errorf("set %s=%s: %w", opt.ID, effort, err)
			}
		}
	}
	return nil
}

func splitModelEffort(model string) (string, string) {
	for _, suffix := range []string{"-xhigh", "-high", "-medium", "-low", "-minimal"} {
		if strings.HasSuffix(model, suffix) {
			return strings.TrimSuffix(model, suffix), strings.TrimPrefix(suffix, "-")
		}
	}
	return model, ""
}

func (a *acpConn) readLoop() {
	for {
		var m acpMessage
		if err := a.dec.Decode(&m); err != nil {
			a.failPending(err)
			return
		}
		if m.Method != "" {
			if len(m.ID) > 0 && string(m.ID) != "null" {
				go a.handleRequest(m)
			} else {
				a.handleNotification(m)
			}
			continue
		}
		var id int
		if len(m.ID) == 0 || json.Unmarshal(m.ID, &id) != nil {
			continue
		}
		a.pendingMu.Lock()
		ch := a.pending[id]
		delete(a.pending, id)
		a.pendingMu.Unlock()
		if ch != nil {
			ch <- acpCallResult{msg: &m}
		}
	}
}

func (a *acpConn) failPending(err error) {
	a.pendingMu.Lock()
	for id, ch := range a.pending {
		ch <- acpCallResult{err: err}
		delete(a.pending, id)
	}
	a.pendingMu.Unlock()
}

func (a *acpConn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	a.pendingMu.Lock()
	a.nextID++
	id := a.nextID
	ch := make(chan acpCallResult, 1)
	a.pending[id] = ch
	a.pendingMu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	a.writeMu.Lock()
	_, err = a.stdin.Write(append(raw, '\n'))
	a.writeMu.Unlock()
	if err != nil {
		a.pendingMu.Lock()
		delete(a.pending, id)
		a.pendingMu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		a.pendingMu.Lock()
		delete(a.pending, id)
		a.pendingMu.Unlock()
		return nil, ctx.Err()
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		if res.msg.Error != nil {
			return nil, fmt.Errorf("%s (code %d)", res.msg.Error.Message, res.msg.Error.Code)
		}
		return res.msg.Result, nil
	}
}

func (a *acpConn) handleNotification(m acpMessage) {
	if m.Method != "session/update" {
		return
	}
	var p struct {
		Update struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"`
			ToolCallID    string          `json:"toolCallId"`
			Title         string          `json:"title"`
			Status        string          `json:"status"`
		} `json:"update"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	u := p.Update
	switch u.SessionUpdate {
	case "agent_message_chunk":
		var c struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(u.Content, &c) == nil && c.Type == "text" && c.Text != "" {
			a.textMu.Lock()
			a.text.WriteString(c.Text)
			a.textMu.Unlock()
			if a.sink != nil {
				_, _ = io.WriteString(a.sink, c.Text)
			}
		}
	}
}

func (a *acpConn) handleRequest(m acpMessage) {
	var params map[string]json.RawMessage
	_ = json.Unmarshal(m.Params, &params)
	switch m.Method {
	case "session/request_permission":
		a.handlePermissionRequest(m.ID, params)
	case "fs/read_text_file":
		a.handleReadFileRequest(m.ID, params)
	default:
		a.replyError(m.ID, -32601, "method not found: "+m.Method)
	}
}

func (a *acpConn) handlePermissionRequest(id json.RawMessage, params map[string]json.RawMessage) {
	var p struct {
		ToolCall struct {
			Kind string `json:"kind"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(marshalRaw(params), &p)
	allow := p.ToolCall.Kind == "read" || p.ToolCall.Kind == "search" || p.ToolCall.Kind == "think"
	var picked, fallback string
	for _, o := range p.Options {
		if allow && (o.Kind == "allow_once" || o.Kind == "allow_always") {
			picked = o.OptionID
			if o.Kind == "allow_once" {
				break
			}
		}
		if !allow && (o.Kind == "reject_once" || o.Kind == "reject_always") {
			picked = o.OptionID
			if o.Kind == "reject_once" {
				break
			}
		}
		if fallback == "" {
			fallback = o.OptionID
		}
	}
	if picked == "" {
		picked = fallback
	}
	if picked == "" {
		a.replyRaw(id, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
		return
	}
	a.replyRaw(id, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": picked}})
}

func marshalRaw(m map[string]json.RawMessage) []byte {
	raw, _ := json.Marshal(m)
	return raw
}

func (a *acpConn) handleReadFileRequest(id json.RawMessage, params map[string]json.RawMessage) {
	var p struct {
		Path  string `json:"path"`
		Line  int    `json:"line"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(marshalRaw(params), &p); err != nil || p.Path == "" {
		a.replyError(id, -32602, "invalid read params")
		return
	}
	resolved, err := filepath.EvalSymlinks(p.Path)
	if err != nil {
		a.replyError(id, -32000, "read denied or missing: "+p.Path)
		return
	}
	if !sandbox.WithinPath(a.root, resolved) {
		a.replyError(id, -32000, "read outside workspace denied")
		return
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		a.replyError(id, -32000, err.Error())
		return
	}
	content := string(raw)
	if p.Line > 1 || p.Limit > 0 {
		lines := strings.SplitAfter(content, "\n")
		start := p.Line - 1
		if start < 0 {
			start = 0
		}
		if start > len(lines) {
			start = len(lines)
		}
		lines = lines[start:]
		if p.Limit > 0 && p.Limit < len(lines) {
			lines = lines[:p.Limit]
		}
		content = strings.Join(lines, "")
	}
	a.replyRaw(id, map[string]any{"content": content})
}

func (a *acpConn) replyRaw(id json.RawMessage, result any) {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	raw = append(raw, '\n')
	a.writeMu.Lock()
	_, _ = a.stdin.Write(raw)
	a.writeMu.Unlock()
}

func (a *acpConn) replyError(id json.RawMessage, code int, message string) {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
	raw = append(raw, '\n')
	a.writeMu.Lock()
	_, _ = a.stdin.Write(raw)
	a.writeMu.Unlock()
}

func (a *acpConn) errTail() string {
	if a.stderr == nil {
		return ""
	}
	tail := lastLines(a.stderr.String(), 4)
	if tail == "" {
		return ""
	}
	return "; stderr: " + redactSecrets(tail)
}

func (a *acpConn) stop() {
	a.once.Do(func() {
		_ = a.stdin.Close()
		if a.cmd.Process != nil {
			_ = terminateProcessGroup(a.cmd.Process.Pid)
		}
		select {
		case <-a.waitCh:
		case <-time.After(4 * time.Second):
			if a.cmd.Process != nil {
				_ = killProcessGroup(a.cmd.Process.Pid)
			}
			<-a.waitCh
		}
	})
}
