package layergen

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// HarnessStatus describes one supported ACP harness for the settings UI:
// whether its CLI and ACP adapter are installed, whether authentication
// looks ready, and the exact setup commands when something is missing.
type HarnessStatus struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	Binary            string   `json:"binary"`
	BinaryPath        string   `json:"binaryPath,omitempty"`
	Adapter           string   `json:"adapter"`
	AdapterPath       string   `json:"adapterPath,omitempty"`
	Version           string   `json:"version,omitempty"`
	Installed         bool     `json:"installed"`
	AdapterFound      bool     `json:"adapterFound"`
	Authenticated     bool     `json:"authenticated"`
	Ready             bool     `json:"ready"`
	Status            string   `json:"status"`
	StatusDetail      string   `json:"statusDetail"`
	SetupInstructions []string `json:"setupInstructions"`
}

type harnessDescriptor struct {
	id, name, description, bin, adapter string
	authArgs                            []string
	authCheck                           func(string) bool
	setup                               []string
}

// InspectHarnesses probes the supported harnesses without sending review
// data anywhere. Each probe is bounded and best-effort so the settings page
// always responds even when a CLI is missing or slow.
func InspectHarnesses(ctx context.Context) []HarnessStatus {
	descs := []harnessDescriptor{
		{
			id: "agy", name: "Antigravity (agy)", description: "Gemini Helium/Hydrogen through the agy ACP server.",
			bin: "agy", adapter: "agy acp --sandbox",
			authArgs: []string{"usage", "--json"},
			authCheck: func(out string) bool {
				return strings.Contains(out, `"status":"SUCCESS"`) || strings.Contains(out, `"status": "SUCCESS"`)
			},
			setup: []string{"Install the agy CLI and make sure `agy` is on PATH.", "Sign in with `agy login` (or `agy acp --login`)."},
		},
		{
			id: "opencode", name: "OpenCode", description: "OpenCode's native ACP server with any configured provider/model.",
			bin: "opencode", adapter: "opencode acp",
			authArgs:  []string{"auth", "list"},
			authCheck: func(out string) bool { return strings.TrimSpace(out) != "" },
			setup:     []string{"Install OpenCode and make sure `opencode` is on PATH.", "Connect a provider with `opencode auth login`."},
		},
		{
			id: "codex", name: "Codex", description: "OpenAI Codex through the codex-acp adapter.",
			bin: "codex", adapter: "codex-acp",
			authArgs: []string{"login", "status"},
			authCheck: func(out string) bool {
				lower := strings.ToLower(out)
				return strings.Contains(lower, "logged in") || strings.Contains(lower, "authenticated")
			},
			setup: []string{"Install Codex CLI and make sure `codex` is on PATH.", "Install the ACP adapter: `npm install -g @agentclientprotocol/codex-acp`.", "Sign in with `codex login`."},
		},
		{
			id: "claude", name: "Claude Code", description: "Claude Code through the claude-code-acp adapter.",
			bin: "claude", adapter: "claude-code-acp",
			authArgs: []string{"auth", "status"},
			authCheck: func(out string) bool {
				var res struct {
					LoggedIn bool `json:"loggedIn"`
				}
				if json.Unmarshal([]byte(out), &res) == nil {
					return res.LoggedIn
				}
				return strings.Contains(strings.ToLower(out), "logged in")
			},
			setup: []string{"Install Claude Code and make sure `claude` is on PATH.", "Install the ACP adapter: `npm install -g @agentclientprotocol/claude-code-acp`.", "Authenticate with `claude auth login`."},
		},
	}
	out := make([]HarnessStatus, len(descs))
	done := make(chan struct{}, len(descs))
	for i := range descs {
		go func(i int) {
			out[i] = probeHarness(ctx, descs[i])
			done <- struct{}{}
		}(i)
	}
	for range descs {
		<-done
	}
	return out
}

func probeHarness(parent context.Context, d harnessDescriptor) HarnessStatus {
	st := HarnessStatus{
		ID: d.id, Name: d.name, Description: d.description,
		Binary: d.bin, Adapter: d.adapter,
		SetupInstructions: append([]string(nil), d.setup...),
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if path, err := exec.LookPath(d.bin); err == nil {
		st.Installed = true
		st.BinaryPath = path
		if v := commandOutput(ctx, path, "--version"); v != "" {
			st.Version = firstLine(v)
		}
	}
	if d.adapter == "agy acp --sandbox" || d.adapter == "opencode acp" {
		st.AdapterFound = st.Installed
		st.AdapterPath = st.BinaryPath
	} else if path, err := exec.LookPath(d.adapter); err == nil {
		st.AdapterFound = true
		st.AdapterPath = path
	}
	if !st.Installed || !st.AdapterFound {
		st.Status = "needs-setup"
		st.StatusDetail = "Missing CLI or ACP adapter"
		return st
	}
	if st.BinaryPath != "" && len(d.authArgs) > 0 {
		if out, ok := commandOutputOK(ctx, st.BinaryPath, d.authArgs...); ok && d.authCheck(out) {
			st.Authenticated = true
		}
	}
	st.Ready = st.Authenticated
	switch {
	case st.Authenticated:
		st.Status = "ready"
		st.StatusDetail = "Installed and authenticated"
	case st.Installed && st.AdapterFound:
		st.Status = "needs-auth"
		st.StatusDetail = "Installed — authentication not verified"
	default:
		st.Status = "needs-setup"
		st.StatusDetail = "Missing CLI or ACP adapter"
	}
	return st
}

func commandOutput(ctx context.Context, bin string, args ...string) string {
	out, ok := commandOutputOK(ctx, bin, args...)
	if !ok {
		return ""
	}
	return out
}

func commandOutputOK(ctx context.Context, bin string, args ...string) (string, bool) {
	cmd := exec.CommandContext(ctx, bin, args...)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return string(raw), false
	}
	return string(raw), true
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
