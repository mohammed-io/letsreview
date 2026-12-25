package layergen

// Per-harness MCP wiring tests (QALAMIO-77 rev 2): the staging funnel
// leaves each harness's config in the run tree, and the codex argv builder
// declares the same append server inline.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/sandbox"
)

// TestMain stages a stub letsreview-append on PATH for the whole package:
// MCP staging resolves the append binary (exec.LookPath, then a sibling of
// the running executable), and the gate must stay green on machines
// without the real binary installed. Nothing executes the stub — staging
// only locates it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "letsreview-append-stub-")
	if err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	defer os.RemoveAll(dir)
	stub := filepath.Join(dir, sandbox.AppendServerName)
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		os.Stderr.WriteString(err.Error())
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// TestCodexMCPOverrides pins the inline -c override form. The value side
// of -c is parsed as TOML with a literal-string fallback (codex-cli
// --help): the absolute binary path rides the string fallback unquoted,
// while the args value is an inline TOML array. Verified live against
// codex-cli 0.157.1: `codex mcp get letsreview-append -c
// mcp_servers.letsreview-append.command=... -c
// mcp_servers.letsreview-append.args=[...]` merges both flags into one
// server entry (command and args shown together), which is why the split
// dotted-leaf form is pinned over a single inline-table override.
func TestCodexMCPOverrides(t *testing.T) {
	const bin = "/opt/letsreview/bin/letsreview-append"
	tests := []struct {
		name string
		cfg  RunnerConfig
		want []string // exact argv
	}{
		{
			name: "pinned run declares the append server",
			cfg: RunnerConfig{
				Bin: "codex", Model: "m", WorkspaceDir: "/run/inputs",
				sandboxDir: "/run", appendBin: bin,
			},
			want: []string{
				"exec",
				"-s", "read-only",
				"--ephemeral",
				"--ignore-rules",
				"--skip-git-repo-check",
				"-C", "/run/inputs",
				"-m", "m",
				"-c", "mcp_servers.letsreview-append.command=" + bin,
				"-c", `mcp_servers.letsreview-append.args=["serve","--sandbox","/run"]`,
			},
		},
		{
			// Unpinned configs (display-only paths, tests) keep today's
			// argv: overrides ride only when the staging funnel set both
			// fields.
			name: "unpinned run stays override-free",
			cfg:  RunnerConfig{Bin: "codex", Model: "m", WorkspaceDir: "/run/inputs"},
			want: []string{
				"exec",
				"-s", "read-only",
				"--ephemeral",
				"--ignore-rules",
				"--skip-git-repo-check",
				"-C", "/run/inputs",
				"-m", "m",
			},
		},
		{
			name: "reasoning override still composes",
			cfg: RunnerConfig{
				Bin: "codex", Model: "m", Reasoning: "low", WorkspaceDir: "/run/inputs",
				sandboxDir: "/run", appendBin: bin,
			},
			want: []string{
				"exec",
				"-s", "read-only",
				"--ephemeral",
				"--ignore-rules",
				"--skip-git-repo-check",
				"-C", "/run/inputs",
				"-m", "m",
				"-c", "model_reasoning_effort=low",
				"-c", "mcp_servers.letsreview-append.command=" + bin,
				"-c", `mcp_servers.letsreview-append.args=["serve","--sandbox","/run"]`,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args, err := tc.cfg.argsFor("PROMPT")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(args, "\x00") != strings.Join(tc.want, "\x00") {
				t.Fatalf("argv = %q, want %q", args, tc.want)
			}
			// Never a bypass flag, with or without overrides.
			joined := strings.Join(args, " ")
			for _, bypass := range []string{"--dangerously", "--yolo", "bypass"} {
				if strings.Contains(joined, bypass) {
					t.Fatalf("argv carries %q: %s", bypass, joined)
				}
			}
		})
	}
}

// TestStageInputsStagesMCPConfigs walks the real staging funnel: a staged
// run must carry the agy config the default harness discovers, pinned to
// the same resolved binary and run dir the funnel reports.
func TestStageInputsStagesMCPConfigs(t *testing.T) {
	repo := t.TempDir()
	p := NewPipeline(Options{RepoPath: repo})
	st, _, _, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()

	if st.AppendBin == "" || !filepath.IsAbs(st.AppendBin) {
		t.Fatalf("AppendBin = %q, want an absolute path", st.AppendBin)
	}
	if filepath.Base(st.AppendBin) != sandbox.AppendServerName {
		t.Fatalf("AppendBin = %q, want the %s binary", st.AppendBin, sandbox.AppendServerName)
	}

	// The default harness (agy) gets its config; nothing else is staged
	// for a default run.
	configPath := filepath.Join(st.Dir, filepath.FromSlash(sandbox.AgyMCPConfigRelPath))
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(configPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("agy config perms = %v (err %v), want 0600", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(st.Dir, ".agents")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf(".agents perms = %v (err %v), want 0700", fi, err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse staged config: %v", err)
	}
	srv, ok := cfg.MCPServers[sandbox.AppendServerName]
	if !ok {
		t.Fatalf("staged config missing %s entry: %s", sandbox.AppendServerName, raw)
	}
	if srv.Command != st.AppendBin {
		t.Fatalf("config command = %q, want the resolved %q", srv.Command, st.AppendBin)
	}
	if strings.Join(srv.Args, "\x00") != strings.Join(sandbox.AppendServeArgs(st.Dir), "\x00") {
		t.Fatalf("config args = %v, want %v", srv.Args, sandbox.AppendServeArgs(st.Dir))
	}
	if _, err := os.Stat(filepath.Join(st.Dir, sandbox.OpencodeMCPConfigRelPath)); !os.IsNotExist(err) {
		t.Fatalf("opencode.json staged for an agy-only run, stat err = %v", err)
	}
}

// TestStageInputsCodexRunStagesNoFiles pins the "only harnesses in use"
// choice: a codex-only run stages no config files at all (its transport is
// the inline argv override), while the resolved binary still pins every
// adapter.
func TestStageInputsCodexRunStagesNoFiles(t *testing.T) {
	repo := t.TempDir()
	p := NewPipeline(Options{
		RepoPath:    repo,
		Bin:         "codex",
		LayersBin:   "codex",
		ReviewBin:   "codex",
		SecurityBin: "codex",
		DiagramsBin: "codex",
		DescribeBin: "codex",
	})
	st, _, _, err := p.stageInputsFromRaw(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	defer st.remove()
	if st.AppendBin == "" {
		t.Fatal("AppendBin must resolve even when no config file is staged")
	}
	for _, rel := range []string{sandbox.AgyMCPConfigRelPath, sandbox.OpencodeMCPConfigRelPath} {
		if _, err := os.Stat(filepath.Join(st.Dir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s staged for a codex-only run, stat err = %v", rel, err)
		}
	}
	// The codex adapters from this run carry the argv overrides.
	runners := p.opts.runnersFor(st)
	for name, r := range runners {
		if r.Bin != "codex" {
			t.Fatalf("%s bin = %q, want codex", name, r.Bin)
		}
		args, err := r.argsFor("PROMPT")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, "\x00")
		if !strings.Contains(joined, "mcp_servers.letsreview-append.command="+st.AppendBin) ||
			!strings.Contains(joined, `mcp_servers.letsreview-append.args=["serve","--sandbox","`+st.Dir+`"]`) {
			t.Fatalf("%s argv missing append overrides: %q", name, args)
		}
	}
}

// TestMCPHarnessesCoversConfiguredHarnesses pins the "harnesses in use"
// set the staging funnel passes to the sandbox: per-pass adapters plus
// configured second opinions, deduped; unknown harnesses fail closed.
func TestMCPHarnessesCoversConfiguredHarnesses(t *testing.T) {
	tests := []struct {
		name    string
		opts    Options
		want    []string
		wantErr bool
	}{
		{
			name: "defaults are agy only",
			opts: Options{},
			want: []string{"agy"},
		},
		{
			name: "per-pass bins union",
			opts: Options{Bin: "agy", LayersBin: "codex", ReviewBin: "opencode"},
			want: []string{"agy", "codex", "opencode"},
		},
		{
			name: "second opinions join the set",
			opts: Options{Bin: "agy", SecuritySecond: SecondOpinionConfig{Bin: "codex", Model: "m"}, ReviewSecond: SecondOpinionConfig{Bin: "agy", Model: "m"}},
			want: []string{"agy", "codex"},
		},
		{
			name:    "unknown harness fails closed",
			opts:    Options{Bin: "bogus-harness"},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.opts.mcpHarnesses()
			if tc.wantErr {
				if err == nil {
					t.Fatal("want error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("mcpHarnesses = %v, want %v", got, tc.want)
			}
		})
	}
}
