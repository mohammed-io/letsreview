package sandbox

// Per-harness MCP wiring for the append server (QALAMIO-77 rev 2).
//
// The append binary is a dual-mode tool: beside the stdin CLI it serves
// the letsreview-append MCP stdio server rooted at this run's sandbox
// (add/del tools writing the WAL). Each supported harness reaches that
// server through its own channel, and Bootstrap's staging funnel stages
// the channel per run:
//
//	agy       .agents/mcp_config.json in the run directory (the harness
//	          cwd), the standard {"mcpServers": {name: {command, args}}}
//	          shape
//	opencode  opencode.json in the run directory (discovered from cwd),
//	          {"mcp": {name: {type, command, enabled}}} shape
//	codex     no staged file: the RunnerConfig argv builder declares the
//	          same server as inline -c TOML overrides (relocating
//	          CODEX_HOME would move auth, so inline overrides win)
//
// Configs are 0600 inside the 0700 tree, per-run, and removed with the
// sandbox; a fresh Bootstrap never sees a previous run's wiring. The
// binary is resolved once per staging call — exec.LookPath first, then a
// sibling of the running executable (go install lays the append command
// next to the server binary) — and every staged config pins the same
// absolute path the codex argv overrides carry, so a run's MCP wiring
// cannot disagree with itself.

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// AppendServerName is the MCP server id every harness config declares:
// the append binary serving this run's WAL over stdio.
const AppendServerName = "letsreview-append"

// Canonical harness names for MCP staging. layergen's capability table
// returns these as HarnessCaps.Name, so a harness renamed there fails
// closed here instead of staging configs nothing discovers.
const (
	HarnessAgy      = "agy"
	HarnessCodex    = "codex"
	HarnessOpencode = "opencode"
)

// Config file names staged per harness, relative to the run directory.
const (
	AgyMCPConfigRelPath      = ".agents/mcp_config.json"
	OpencodeMCPConfigRelPath = "opencode.json"
)

// AppendServeArgs returns the args side of the append server launch: the
// binary in MCP server mode rooted at the run directory. Split shapes
// (agy's {command, args}) use it directly; flat argv shapes prepend the
// binary via AppendServeCommand.
func AppendServeArgs(runDir string) []string {
	return []string{"serve", "--sandbox", runDir}
}

// AppendServeCommand returns the full argv that launches the append
// server for one run.
func AppendServeCommand(bin, runDir string) []string {
	return append([]string{bin}, AppendServeArgs(runDir)...)
}

// appendBinaryLocator resolves the letsreview-append binary for one
// staging call. Package-level so tests pin a deterministic path; host
// code never reassigns it.
var appendBinaryLocator = resolveHostAppendBinary

// StageMCPConfigs stages the MCP configuration for the named harnesses
// and returns the resolved absolute letsreview-append binary path every
// staged config — and codex's inline argv overrides — must pin, so one
// run's wiring cannot disagree with itself.
//
// Only the named harnesses are staged: layergen passes the canonical
// names of the harnesses this run may launch, so a codex-only run stages
// nothing and unused harnesses never leave config files behind. Unknown
// names fail closed: a harness without a declared MCP channel would
// silently lose the append transport. Codex stages no file (its argv
// builder overrides inline) but is still a valid name.
func (s *Sandbox) StageMCPConfigs(harnesses []string) (string, error) {
	bin, err := appendBinaryLocator()
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(harnesses))
	seen := map[string]bool{}
	for _, h := range harnesses {
		if !seen[h] {
			seen[h] = true
			names = append(names, h)
		}
	}
	// Sorted for deterministic staging (and deterministic errors when
	// several names are invalid).
	sort.Strings(names)
	for _, h := range names {
		relPath, stages, err := mcpConfigRelPath(h)
		if err != nil {
			return "", err
		}
		if !stages {
			continue
		}
		data, err := mcpConfigJSON(h, bin, s.Dir)
		if err != nil {
			return "", err
		}
		if _, err := s.stageConfigFile(relPath, data); err != nil {
			return "", err
		}
		slog.Debug("sandbox: staged MCP config", "harness", h, "path", filepath.Join(s.Dir, filepath.FromSlash(relPath)))
	}
	return bin, nil
}

// mcpConfigRelPath returns the config file the harness auto-discovers,
// relative to the run directory, and whether the harness takes a staged
// file at all (codex rides inline argv overrides instead). Unsupported
// harnesses fail closed with an actionable error.
func mcpConfigRelPath(harness string) (relPath string, stages bool, err error) {
	switch harness {
	case HarnessAgy:
		return AgyMCPConfigRelPath, true, nil
	case HarnessOpencode:
		return OpencodeMCPConfigRelPath, true, nil
	case HarnessCodex:
		return "", false, nil
	default:
		return "", false, fmt.Errorf("harness %q has no staged MCP config support (known: %s, %s, %s)", harness, HarnessAgy, HarnessCodex, HarnessOpencode)
	}
}

// mcpConfigJSON renders one harness's config file with the append server
// entry pinned to bin and the run directory. Exact bytes are pinned by
// tests: field order follows the ticket's declared shapes.
func mcpConfigJSON(harness, bin, runDir string) ([]byte, error) {
	switch harness {
	case HarnessAgy:
		return json.Marshal(agyMCPConfig{MCPServers: map[string]agyMCPServer{
			AppendServerName: {Command: bin, Args: AppendServeArgs(runDir)},
		}})
	case HarnessOpencode:
		return json.Marshal(opencodeMCPConfig{MCP: map[string]opencodeMCPServer{
			AppendServerName: {Type: "local", Command: AppendServeCommand(bin, runDir), Enabled: true},
		}})
	default:
		return nil, fmt.Errorf("harness %q has no staged MCP config support", harness)
	}
}

// agyMCPConfig is the standard {"mcpServers": {name: {command, args}}}
// shape agy auto-discovers at .agents/mcp_config.json in its cwd.
type agyMCPConfig struct {
	MCPServers map[string]agyMCPServer `json:"mcpServers"`
}

type agyMCPServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// opencodeMCPConfig is the {"mcp": {name: {type, command, enabled}}}
// shape opencode discovers from opencode.json in its cwd (OPENCODE_CONFIG
// is the explicit fallback, unused here).
type opencodeMCPConfig struct {
	MCP map[string]opencodeMCPServer `json:"mcp"`
}

type opencodeMCPServer struct {
	Type    string   `json:"type"`
	Command []string `json:"command"`
	Enabled bool     `json:"enabled"`
}

// stageConfigFile writes one MCP config under the run directory at
// relPath — at most one directory plus a filename, e.g.
// ".agents/mcp_config.json". Every element must pass the same plain-name
// checks as StageFile (traversal, control characters); intermediate
// directories are created 0700 and the file lands 0600 as a regular file,
// mirroring staged inputs.
func (s *Sandbox) stageConfigFile(relPath string, data []byte) (string, error) {
	parts := strings.Split(relPath, "/")
	if len(parts) == 0 || len(parts) > 2 {
		return "", fmt.Errorf("MCP config path %q must be a plain filename or one directory plus filename", relPath)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.Contains(part, "..") {
			return "", fmt.Errorf("MCP config path %q must not traverse directories", relPath)
		}
		if err := RejectControlChars(part); err != nil {
			return "", err
		}
	}
	if len(parts) == 2 {
		dir := filepath.Join(s.Dir, filepath.FromSlash(parts[0]))
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return "", fmt.Errorf("create MCP config dir %s: %w", parts[0], err)
		}
		// Re-assert 0700 so the tree never depends on the umask, whether
		// the directory is fresh or left over from a re-staging.
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", fmt.Errorf("create MCP config dir %s: %w", parts[0], err)
		}
	}
	path := filepath.Join(s.Dir, filepath.FromSlash(relPath))
	if !WithinPath(s.Dir, path) {
		return "", fmt.Errorf("MCP config path %q escapes the run directory", relPath)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("stage MCP config %s: %w", relPath, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("stage MCP config %s: %w", relPath, err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("stage MCP config %s: %w", relPath, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", fmt.Errorf("staged MCP config %s is not a regular file", relPath)
	}
	return path, nil
}

// resolveHostAppendBinary locates the append binary on this machine:
// exec.LookPath first, then a sibling of the running executable (go
// install lays the append command next to the server binary in GOPATH/
// GOBIN). The result is absolute — staged configs and child argv must not
// depend on the process cwd.
func resolveHostAppendBinary() (string, error) {
	return resolveAppendBinary(exec.LookPath, os.Executable)
}

// resolveAppendBinary is the injectable core: lookPath finds binaries on
// PATH, exePath locates the running executable for the sibling fallback.
func resolveAppendBinary(lookPath func(string) (string, error), exePath func() (string, error)) (string, error) {
	if p, err := lookPath(AppendServerName); err == nil {
		return absoluteAppendBin(p)
	}
	exe, err := exePath()
	if err != nil {
		return "", fmt.Errorf("locate %s: not on PATH and cannot resolve the running executable: %w", AppendServerName, err)
	}
	sibling := filepath.Join(filepath.Dir(exe), AppendServerName)
	if st, err := os.Stat(sibling); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
		return absoluteAppendBin(sibling)
	}
	return "", fmt.Errorf("locate %s: not on PATH and not beside %s (install it with go install ./cmd/letsreview-append or add it to PATH)", AppendServerName, exe)
}

// absoluteAppendBin pins a resolved binary to its absolute form.
func absoluteAppendBin(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", fmt.Errorf("resolve %s path: %w", AppendServerName, err)
	}
	return abs, nil
}
