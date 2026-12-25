package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// pinAppendBinary swaps the binary locator for one test and restores it.
func pinAppendBinary(t *testing.T, bin string) {
	t.Helper()
	prev := appendBinaryLocator
	appendBinaryLocator = func() (string, error) { return bin, nil }
	t.Cleanup(func() { appendBinaryLocator = prev })
}

func TestStageMCPConfigsPerHarness(t *testing.T) {
	const bin = "/opt/letsreview/bin/letsreview-append"
	tests := []struct {
		name      string
		harnesses []string
		// wantFiles maps run-dir-relative paths to exact bytes; codex
		// stages nothing, so a codex-only run stages no files at all.
		wantFiles map[string]string
	}{
		{
			name:      "agy",
			harnesses: []string{"agy"},
			wantFiles: map[string]string{
				// Field order follows the declared shape; exact bytes pinned.
				".agents/mcp_config.json": `{"mcpServers":{"letsreview-append":{"command":"/opt/letsreview/bin/letsreview-append","args":["serve","--sandbox","RUNDIR"]}}}`,
			},
		},
		{
			name:      "opencode",
			harnesses: []string{"opencode"},
			wantFiles: map[string]string{
				"opencode.json": `{"mcp":{"letsreview-append":{"type":"local","command":["/opt/letsreview/bin/letsreview-append","serve","--sandbox","RUNDIR"],"enabled":true}}}`,
			},
		},
		{
			name:      "codex stages no file",
			harnesses: []string{"codex"},
			wantFiles: map[string]string{},
		},
		{
			name:      "all three",
			harnesses: []string{"agy", "codex", "opencode"},
			wantFiles: map[string]string{
				".agents/mcp_config.json": `{"mcpServers":{"letsreview-append":{"command":"/opt/letsreview/bin/letsreview-append","args":["serve","--sandbox","RUNDIR"]}}}`,
				"opencode.json":           `{"mcp":{"letsreview-append":{"type":"local","command":["/opt/letsreview/bin/letsreview-append","serve","--sandbox","RUNDIR"],"enabled":true}}}`,
			},
		},
		{
			// Duplicate names stage once: a repeated harness must not
			// error or double-write.
			name:      "duplicates deduped",
			harnesses: []string{"agy", "agy"},
			wantFiles: map[string]string{
				".agents/mcp_config.json": `{"mcpServers":{"letsreview-append":{"command":"/opt/letsreview/bin/letsreview-append","args":["serve","--sandbox","RUNDIR"]}}}`,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sb, err := Bootstrap(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer sb.Close()
			pinAppendBinary(t, bin)

			gotBin, err := sb.StageMCPConfigs(tc.harnesses)
			if err != nil {
				t.Fatal(err)
			}
			if gotBin != bin {
				t.Fatalf("StageMCPConfigs bin = %q, want %q", gotBin, bin)
			}
			for rel, want := range tc.wantFiles {
				raw, err := os.ReadFile(filepath.Join(sb.Dir, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatalf("staged %s: %v", rel, err)
				}
				wantJSON := strings.ReplaceAll(want, "RUNDIR", sb.Dir)
				if string(raw) != wantJSON {
					t.Fatalf("%s = %s, want %s", rel, raw, wantJSON)
				}
			}
			// Nothing else may land in the run tree.
			entries, err := os.ReadDir(sb.Dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, e.Name())
			}
			for _, want := range []string{"inputs", "output"} {
				found := false
				for _, name := range got {
					if name == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("run dir must keep %s, entries = %v", want, got)
				}
			}
			for _, e := range entries {
				switch e.Name() {
				case "inputs", "output", ".agents", "opencode.json":
				default:
					t.Fatalf("unexpected run-dir entry %q (entries = %v)", e.Name(), got)
				}
			}
		})
	}
}

func TestStageMCPConfigsPermissions(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	pinAppendBinary(t, "/bin/letsreview-append")
	if _, err := sb.StageMCPConfigs([]string{"agy", "opencode"}); err != nil {
		t.Fatal(err)
	}
	// The intermediate .agents directory is 0700, every config file 0600.
	dir := filepath.Join(sb.Dir, ".agents")
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf(".agents mode = %v, want dir 0700", st.Mode())
	}
	for _, rel := range []string{".agents/mcp_config.json", "opencode.json"} {
		st, err := os.Stat(filepath.Join(sb.Dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("%s perms = %o, want 0600", rel, st.Mode().Perm())
		}
	}
}

func TestStageMCPConfigsRejectsUnknownHarness(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	pinAppendBinary(t, "/bin/letsreview-append")
	if _, err := sb.StageMCPConfigs([]string{"bogus-harness"}); err == nil {
		t.Fatal("unknown harness must fail closed")
	} else if !strings.Contains(err.Error(), "bogus-harness") {
		t.Fatalf("error must name the harness, got: %v", err)
	}
	// A failed staging must not leave partial config files behind.
	if _, err := os.Stat(filepath.Join(sb.Dir, "opencode.json")); !os.IsNotExist(err) {
		t.Fatalf("failed staging left a config behind, stat err = %v", err)
	}
}

func TestStageConfigFileRejectsHostilePaths(t *testing.T) {
	sb, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	for _, rel := range []string{
		"",                       // empty
		"../escape.json",         // traversal
		".agents/../escape.json", // traversal through the config dir
		"a/b/c.json",             // deeper than one directory
		".agents//mcp.json",      // empty element
		"bad\x1b[31m.json",       // control characters
		"over\x00null.json",
	} {
		if _, err := sb.stageConfigFile(rel, []byte("{}")); err == nil {
			t.Fatalf("stageConfigFile(%q) should be rejected", rel)
		}
	}
}

func TestStageMCPConfigsPerRunIsolation(t *testing.T) {
	pinAppendBinary(t, "/bin/letsreview-append")
	first, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.StageMCPConfigs([]string{"agy"}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// A fresh run's tree must not carry the previous run's configs, and
	// its configs pin its own run dir, never another run's.
	second, err := Bootstrap(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := os.Stat(filepath.Join(second.Dir, ".agents")); !os.IsNotExist(err) {
		t.Fatalf("fresh run inherited .agents, stat err = %v", err)
	}
	if _, err := second.StageMCPConfigs([]string{"agy"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(second.Dir, ".agents/mcp_config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), second.Dir) || strings.Contains(string(raw), first.Dir) {
		t.Fatalf("config must pin only its own run dir, got %s", raw)
	}
}

func TestResolveAppendBinary(t *testing.T) {
	dir := t.TempDir()
	// An executable sibling of a fake "running executable": the layout go
	// install produces for go build -o dir/letsreview ./cmd/... plus
	// dir/letsreview-append.
	exe := filepath.Join(dir, "letsreview")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(dir, "letsreview-append")
	if err := os.WriteFile(sibling, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	lookFound := func(string) (string, error) { return "/path/on/letsreview-append", nil }
	lookMiss := func(string) (string, error) { return "", exec.ErrNotFound }
	exeAt := func(p string) func() (string, error) {
		return func() (string, error) { return p, nil }
	}
	exeErr := func() (string, error) { return "", errors.New("no exe") }
	// A directory without an append sibling for the both-miss case.
	emptyDir := t.TempDir()

	tests := []struct {
		name    string
		look    func(string) (string, error)
		exe     func() (string, error)
		want    string
		wantErr string
	}{
		{
			name: "PATH hit wins",
			look: lookFound,
			exe:  exeAt(filepath.Join(dir, "nowhere")),
			want: "/path/on/letsreview-append",
		},
		{
			name: "PATH miss falls back to executable sibling",
			look: lookMiss,
			exe:  exeAt(exe),
			want: sibling,
		},
		{
			name:    "PATH miss and no sibling",
			look:    lookMiss,
			exe:     exeAt(filepath.Join(emptyDir, "nowhere")),
			wantErr: "not on PATH and not beside",
		},
		{
			name: "non-executable sibling does not count",
			look: lookMiss,
			exe: func() (string, error) {
				bare := filepath.Join(dir, "bare-exe")
				return bare, nil
			},
			wantErr: "not on PATH and not beside",
		},
		{
			name:    "PATH miss and executable unresolvable",
			look:    lookMiss,
			exe:     exeErr,
			wantErr: "cannot resolve the running executable",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The non-executable sibling case points exePath at a bare
			// directory entry whose letsreview-append sibling exists but
			// carries no exec bit.
			if tc.name == "non-executable sibling does not count" {
				bare := filepath.Join(dir, "bare-exe")
				if err := os.Mkdir(bare, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(bare, "letsreview-append"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
				tc.exe = func() (string, error) { return filepath.Join(bare, "run"), nil }
			}
			got, err := resolveAppendBinary(tc.look, tc.exe)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !filepath.IsAbs(got) {
				t.Fatalf("resolved binary %q must be absolute", got)
			}
			if got != tc.want {
				t.Fatalf("resolved = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAppendServeCommand(t *testing.T) {
	got := AppendServeCommand("/bin/letsreview-append", "/run/dir")
	want := []string{"/bin/letsreview-append", "serve", "--sandbox", "/run/dir"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("AppendServeCommand = %v, want %v", got, want)
	}
	args := AppendServeArgs("/run/dir")
	wantArgs := []string{"serve", "--sandbox", "/run/dir"}
	if strings.Join(args, " ") != strings.Join(wantArgs, " ") {
		t.Fatalf("AppendServeArgs = %v, want %v", args, wantArgs)
	}
}
