package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/mohammed-io/letsreview/internal/config"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

func init() {
	openBrowser = func(string) {}
}

func TestRootCommandNoArgsShowsHelp(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	rootCmd.SetArgs([]string{})
	var stdout bytes.Buffer
	rootCmd.SetOut(&stdout)
	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected error when no args provided")
	}
}

func TestRootCommandWithExplicitPath(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	rootCmd.SetArgs([]string{"/nonexistent/path/that/does/not/exist"})
	var stdout bytes.Buffer
	rootCmd.SetOut(&stdout)
	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected error for nonexistent path")
	}
}

func TestRootCommandAcceptsAddrFlag(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	rootCmd.SetArgs([]string{"--addr", "127.0.0.1:6000", "/nonexistent/path"})
	var stdout bytes.Buffer
	rootCmd.SetOut(&stdout)
	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected error for nonexistent path")
	}
}

func TestMCPCommandExists(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	cmds := rootCmd.Commands()
	found := false
	for _, cmd := range cmds {
		if cmd.Use == "mcp" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected mcp subcommand")
	}
}

func TestStopCommandExists(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	cmds := rootCmd.Commands()
	found := false
	for _, cmd := range cmds {
		if cmd.Use == "stop" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected stop subcommand")
	}
}

func TestStopWithNoServerReportsNotRunning(t *testing.T) {
	var stdout bytes.Buffer
	pidPath := filepath.Join(t.TempDir(), "server.pid")
	origPidFilePath := pidFilePath
	pidFilePath = func() string { return pidPath }
	defer func() { pidFilePath = origPidFilePath }()

	if err := stopServer(&stdout); err != nil {
		t.Fatalf("stop with no server: %v", err)
	}
	if !strings.Contains(stdout.String(), "no letsreview server") {
		t.Fatalf("expected not-running message, got %q", stdout.String())
	}
}

func TestProjectIDIsPathPlusBranch(t *testing.T) {
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v", args, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "init")

	abs, err := filepath.Abs(repo)
	if err != nil {
		t.Fatal(err)
	}
	onMain := projectID(abs)
	if onMain != projectID(abs) {
		t.Fatal("same repo must derive a stable id")
	}
	sum := md5.Sum([]byte(abs + "\x00main"))
	if onMain != hex.EncodeToString(sum[:]) {
		t.Fatalf("expected md5(path + NUL + branch), got %q", onMain)
	}

	// A different branch is a different project.
	runGit("checkout", "-q", "-b", "feature")
	if projectID(abs) == onMain {
		t.Fatal("a branch switch must change the project identity")
	}
}

func TestRegisterProjectAndHeartbeatUseExistingServerAPI(t *testing.T) {
	var registeredPath string
	var heartbeatPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects":
			var req map[string]string
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode register request: %v", err)
			}
			registeredPath = req["repoPath"]
			_ = json.NewEncoder(w).Encode(projectResponse{ID: "abc123", RepoPath: registeredPath, Repo: "repo"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/projects/abc123/heartbeat":
			heartbeatPath = r.URL.Path
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	project, err := registerProject(context.Background(), addr, "/tmp/repo")
	if err != nil {
		t.Fatalf("register project: %v", err)
	}
	if project.ID != "abc123" || registeredPath != "/tmp/repo" {
		t.Fatalf("expected registered project, got %#v path %q", project, registeredPath)
	}
	if err := heartbeat(context.Background(), addr, project.ID); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if heartbeatPath != "/api/projects/abc123/heartbeat" {
		t.Fatalf("expected heartbeat path, got %q", heartbeatPath)
	}
}

func TestWriteAndReadPIDFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := appendPIDFile(path, 12345, "127.0.0.1:55492"); err != nil {
		t.Fatalf("write pid: %v", err)
	}
	entries, err := readAllPIDEntries(path)
	if err != nil {
		t.Fatalf("read pid: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if entries[0].PID != 12345 {
		t.Fatalf("expected pid 12345, got %d", entries[0].PID)
	}
	if entries[0].Addr != "127.0.0.1:55492" {
		t.Fatalf("expected addr, got %q", entries[0].Addr)
	}
}

func TestAppendPIDFileMultipleEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := appendPIDFile(path, 111, "127.0.0.1:55492"); err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if err := appendPIDFile(path, 222, "127.0.0.1:55493"); err != nil {
		t.Fatalf("append 2: %v", err)
	}
	entries, err := readAllPIDEntries(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].PID != 111 || entries[1].PID != 222 {
		t.Fatalf("expected pids 111,222 got %d,%d", entries[0].PID, entries[1].PID)
	}
}

func TestRemovePIDEntryDeletesFileWhenEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	appendPIDFile(path, 111, "127.0.0.1:55492")
	removePIDEntry(path, 111)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("expected pid file deleted after removing last entry")
	}
}

func TestRemovePIDEntryKeepsOthers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	appendPIDFile(path, 111, "127.0.0.1:55492")
	appendPIDFile(path, 222, "127.0.0.1:55493")
	removePIDEntry(path, 111)
	entries, err := readAllPIDEntries(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(entries) != 1 || entries[0].PID != 222 {
		t.Fatalf("expected 1 entry with pid 222, got %v", entries)
	}
}

func TestWritePIDFileCreatesDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "server.pid")
	if err := appendPIDFile(path, 999, "127.0.0.1:9000"); err != nil {
		t.Fatalf("write pid with mkdir: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pid file not created: %v", err)
	}
}

func TestReadPIDFileMissingReturnsError(t *testing.T) {
	_, err := readPIDFile(filepath.Join(t.TempDir(), "nonexistent"))
	if err == nil {
		t.Fatal("expected error for missing pid file")
	}
}

func TestReadPIDFileDefaultsAddr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := appendPIDFile(path, 42, ""); err != nil {
		t.Fatalf("write: %v", err)
	}
	entries, err := readAllPIDEntries(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if entries[0].Addr != defaultAddr {
		t.Fatalf("expected default addr, got %q", entries[0].Addr)
	}
}

func TestIsProcessAliveForCurrentProcess(t *testing.T) {
	if !isProcessAlive(os.Getpid()) {
		t.Fatal("current process should be alive")
	}
}

func TestIsProcessAliveForFakePID(t *testing.T) {
	if isProcessAlive(99999999) {
		t.Fatal("fake pid should not be alive")
	}
}

func TestStopServerCleansStalePID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	origPidFilePath := pidFilePath
	pidFilePath = func() string { return path }
	defer func() { pidFilePath = origPidFilePath }()

	if err := appendPIDFile(path, 99999999, defaultAddr); err != nil {
		t.Fatalf("write: %v", err)
	}
	var stdout bytes.Buffer
	if err := stopServer(&stdout); err != nil {
		t.Fatalf("stop stale: %v", err)
	}
	if !strings.Contains(stdout.String(), "stale") {
		t.Fatalf("expected stale message, got %q", stdout.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale pid file should be removed")
	}
}

func TestRunFindingsPrintsSeverityAndFilters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/change-stack/overview") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"findings":[
			{"id":"F1","severity":"major","file":"src/a.ts","line":22,"title":"missing check","detail":"d1","status":"Observed","labels":["Correctness"],"layerId":5},
			{"id":"F2","severity":"minor","file":"src/b.ts","line":8,"title":"nit","detail":"d2","status":"Informational","labels":[],"layerId":6},
			{"id":"F3","severity":"critical","file":"src/c.ts","line":3,"title":"authz gap","detail":"d3","status":"Needs author action","labels":["Security"],"layerId":7}
		]}`)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	absRepo, _ := filepath.Abs(repo)
	if err := runFindings(context.Background(), &out, addr, absRepo, "", false); err != nil {
		t.Fatal(err)
	}
	human := out.String()
	if !strings.Contains(human, "3 findings, 1 critical, 1 major, 1 minor") {
		t.Fatalf("unexpected summary: %s", human)
	}
	if strings.Index(human, "[CRITICAL]") > strings.Index(human, "[MINOR]") {
		t.Fatalf("expected severity-ordered output:\n%s", human)
	}
	if !strings.Contains(human, "src/a.ts:22  F1 — missing check") {
		t.Fatalf("expected finding line, got:\n%s", human)
	}

	// severity filter keeps only matching findings
	out.Reset()
	if err := runFindings(context.Background(), &out, addr, absRepo, "critical,major", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2 findings, 1 critical, 1 major") || strings.Contains(out.String(), "nit") {
		t.Fatalf("severity filter failed:\n%s", out.String())
	}

	// json output is a filtered array
	out.Reset()
	if err := runFindings(context.Background(), &out, addr, absRepo, "major", true); err != nil {
		t.Fatal(err)
	}
	var parsed []map[string]any
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("json output: %v\n%s", err, out.String())
	}
	if len(parsed) != 1 || parsed[0]["id"] != "F1" {
		t.Fatalf("unexpected json findings: %s", out.String())
	}
}

func TestRunCommentsPrintsSessionAndStates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/sessions"):
			fmt.Fprint(w, `[{"id":"s1","title":"review","createdAt":"2026-09-20T10:00:00Z"},
				{"id":"s2","title":"review","createdAt":"2026-09-20T11:00:00Z"}]`)
		case strings.Contains(r.URL.Path, "/sessions/s2/agent-payload"):
			fmt.Fprint(w, `{"sessionId":"s2","comments":[
				{"id":"c1","filePath":"main.go","startLine":12,"endLine":14,"body":"Rename this.","resolved":false},
				{"id":"c2","filePath":"main.go","startLine":3,"endLine":3,"body":"Done.","resolved":true}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	absRepo, _ := filepath.Abs(repo)
	if err := runComments(context.Background(), &out, addr, absRepo, false); err != nil {
		t.Fatal(err)
	}
	human := out.String()
	if !strings.Contains(human, "session s2: 2 comments, 1 unresolved") {
		t.Fatalf("unexpected summary (want latest session s2):\n%s", human)
	}
	if !strings.Contains(human, "#c1 [open] main.go:12-14") || !strings.Contains(human, "Rename this.") {
		t.Fatalf("unexpected comment block:\n%s", human)
	}
	if !strings.Contains(human, "#c2 [resolved]") {
		t.Fatalf("expected resolved marker:\n%s", human)
	}

	// json output round-trips the payload
	out.Reset()
	if err := runComments(context.Background(), &out, addr, absRepo, true); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		SessionID string `json:"sessionId"`
		Comments  []struct {
			ID string `json:"id"`
		} `json:"comments"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("json output: %v\n%s", err, out.String())
	}
	if parsed.SessionID != "s2" || len(parsed.Comments) != 2 {
		t.Fatalf("unexpected json payload: %s", out.String())
	}
}

func TestClearReviewCache(t *testing.T) {
	mkLayout := func(t *testing.T) (string, string, string) {
		t.Helper()
		outDir := filepath.Join(t.TempDir(), "artifacts")
		stateDir := filepath.Join(t.TempDir(), ".git", "letsreview")
		if err := os.MkdirAll(filepath.Join(outDir, "runs", "abc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{
			filepath.Join(outDir, "layers-output.json"),
			filepath.Join(outDir, "runs", "abc", "review.diff"),
		} {
			if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		statePath := filepath.Join(stateDir, "state.json")
		if err := os.WriteFile(statePath, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		keep := filepath.Join(t.TempDir(), "keep.json")
		if err := os.WriteFile(keep, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return outDir, statePath, keep
	}
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}

	t.Run("removes artifacts and state", func(t *testing.T) {
		outDir, statePath, keep := mkLayout(t)
		if err := clearReviewCache(outDir, statePath); err != nil {
			t.Fatal(err)
		}
		if exists(outDir) || exists(statePath) {
			t.Fatal("cached artifacts and state must be gone")
		}
		if !exists(keep) {
			t.Fatal("files outside the cache paths must be kept")
		}
	})

	t.Run("missing paths are fine", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		if err := clearReviewCache(missing, "", missing); err != nil {
			t.Fatalf("missing cache paths must not error: %v", err)
		}
	})

	t.Run("idempotent", func(t *testing.T) {
		outDir, statePath, _ := mkLayout(t)
		if err := clearReviewCache(outDir, statePath); err != nil {
			t.Fatal(err)
		}
		if err := clearReviewCache(outDir, statePath); err != nil {
			t.Fatalf("second clear must not error: %v", err)
		}
	})
}

// ---- config tier wiring (flag > config file > env > default) ----

// writeConfig writes a config.toml (creating the .letsreview dir).
func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// layersCommand returns the registered `layers` subcommand for flag-level
// tests (ParseFlags + pipelineOptions without running the pipeline).
func layersCommand(t *testing.T) *cobra.Command {
	t.Helper()
	root := newRootCmd(context.Background())
	for _, c := range root.Commands() {
		if c.Name() == "layers" {
			return c
		}
	}
	t.Fatal("layers command not found")
	return nil
}

const (
	globalConfigTOML = `
[harness]
name      = "g-bin"
model     = "g-model"
reasoning = "g-reasoning"
timeout   = "45m"

[second_opinion]
mode = "auto"

[second_opinion.security]
name  = "g-sec2-bin"
model = "g-sec2-model"

[second_opinion.review]
name  = "g-rev2-bin"
model = "g-rev2-model"

[server]
addr = "127.0.0.1:40001"
`
	projectConfigTOML = `
[harness]
name  = "p-bin"
model = "p-model"

[harness.layers]
name  = "p-layers-bin"
model = "p-layers-model"

[harness.review]
name  = "p-rev-bin"
model = "p-rev-model"

[server]
addr = "127.0.0.1:40002"

[db]
path = "~/p.db"
`
)

// configFixture sets HOME (global file), a project config file, and the
// env tier, then returns the loaded config and repo path. Every tier is
// populated so each precedence row proves one tier beat the one below it.
func configFixture(t *testing.T) (cfg *config.Config, repo string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), globalConfigTOML)
	repo = t.TempDir()
	writeConfig(t, filepath.Join(repo, ".letsreview", "config.toml"), projectConfigTOML)
	t.Setenv("LAYERS_BIN", "e-layers-bin")
	t.Setenv("LAYERS_MODEL", "e-layers-model")
	t.Setenv("DESCRIBE_BIN", "e-desc-bin")
	t.Setenv("SECURITY_BIN", "e-sec-bin")
	t.Setenv("REVIEW_BIN", "e-rev-bin")
	t.Setenv("LAYER_BIN", "e-shared-bin")
	t.Setenv("LAYER_MODEL", "e-shared-model")
	t.Setenv("REASONING", "e-reasoning")
	t.Setenv("SECOND_OPINION", "always")
	t.Setenv("SECURITY_SECOND_BIN", "e-sec2-bin")

	loaded, err := config.Load(repo)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return &loaded, repo
}

// TestPipelineOptionsConfigOverEnv pins the heart of the feature: with no
// flags set, a config value displaces the environment variables, and
// per-pass config beats shared config. Pass timings display comes from
// these same Options fields, so a config-set harness surfaces there.
func TestPipelineOptionsConfigOverEnv(t *testing.T) {
	cfg, _ := configFixture(t)
	gen, err := pipelineOptions(layersCommand(t), cfg)
	if err != nil {
		t.Fatalf("pipelineOptions: %v", err)
	}
	cases := []struct {
		name string
		got  string
		want string
	}{
		// Per-pass config beats shared env (LAYERS_BIN) and shared config.
		{"layers bin", gen.LayersBin, "p-layers-bin"},
		{"layers model", gen.LayersModel, "p-layers-model"},
		// Project shared config beats per-pass env (DESCRIBE_BIN).
		{"describe bin", gen.DescribeBin, "p-bin"},
		{"describe model", gen.DescribeModel, "p-model"},
		{"security bin", gen.SecurityBin, "p-bin"},
		{"security model", gen.SecurityModel, "p-model"},
		// Project per-pass config beats project shared config.
		{"review bin", gen.ReviewBin, "p-rev-bin"},
		{"review model", gen.ReviewModel, "p-rev-model"},
		// Config reasoning beats REASONING env.
		{"reasoning", gen.Reasoning, "g-reasoning"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q (flag > project file > global file > env > default)", tc.name, tc.got, tc.want)
		}
	}
	if gen.Timeout != 45*time.Minute {
		t.Errorf("timeout = %v, want 45m from config", gen.Timeout)
	}
	// Second opinion: config mode beats SECOND_OPINION env; config
	// name/model beat SECURITY_SECOND_* env.
	if gen.SecondOpinion != layergen.SecondOpinionAuto {
		t.Errorf("second-opinion mode = %q, want auto from config", gen.SecondOpinion)
	}
	if gen.SecuritySecond.Bin != "g-sec2-bin" || gen.SecuritySecond.Model != "g-sec2-model" {
		t.Errorf("security second = %+v, want config values over env", gen.SecuritySecond)
	}
	if gen.ReviewSecond.Bin != "g-rev2-bin" || gen.ReviewSecond.Model != "g-rev2-model" {
		t.Errorf("review second = %+v, want config values", gen.ReviewSecond)
	}
}

// TestPipelineOptionsFlagsBeatConfig walks the top of the matrix: every
// explicitly-set flag wins over both the project and global files.
func TestPipelineOptionsFlagsBeatConfig(t *testing.T) {
	cases := []struct {
		name  string
		flags []string
		check func(t *testing.T, gen layergen.Options)
	}{
		{
			name:  "per-pass flag beats per-pass config",
			flags: []string{"--layers-bin", "f-layers-bin"},
			check: func(t *testing.T, gen layergen.Options) {
				if gen.LayersBin != "f-layers-bin" {
					t.Errorf("layers bin = %q, want flag value", gen.LayersBin)
				}
			},
		},
		{
			name:  "shared flag beats per-pass config",
			flags: []string{"--bin", "f-shared-bin"},
			check: func(t *testing.T, gen layergen.Options) {
				for _, got := range []string{gen.LayersBin, gen.DescribeBin, gen.SecurityBin, gen.ReviewBin} {
					if got != "f-shared-bin" {
						t.Errorf("shared --bin must win every pass, got %q", got)
					}
				}
			},
		},
		{
			name:  "model flag beats config model",
			flags: []string{"--security-model", "f-sec-model"},
			check: func(t *testing.T, gen layergen.Options) {
				if gen.SecurityModel != "f-sec-model" {
					t.Errorf("security model = %q, want flag value", gen.SecurityModel)
				}
			},
		},
		{
			name:  "reasoning flag beats config reasoning",
			flags: []string{"--reasoning", "f-reasoning"},
			check: func(t *testing.T, gen layergen.Options) {
				if gen.Reasoning != "f-reasoning" {
					t.Errorf("reasoning = %q, want flag value", gen.Reasoning)
				}
			},
		},
		{
			name:  "second-opinion flag beats config mode",
			flags: []string{"--second-opinion", "always"},
			check: func(t *testing.T, gen layergen.Options) {
				if gen.SecondOpinion != layergen.SecondOpinionAlways {
					t.Errorf("second-opinion mode = %q, want always", gen.SecondOpinion)
				}
			},
		},
		{
			name:  "second-opinion bin flag beats config name, config model fills pair",
			flags: []string{"--security-second-bin", "f-sec2-bin"},
			check: func(t *testing.T, gen layergen.Options) {
				if gen.SecuritySecond.Bin != "f-sec2-bin" || gen.SecuritySecond.Model != "g-sec2-model" {
					t.Errorf("security second = %+v, want flag bin with config model", gen.SecuritySecond)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _ := configFixture(t)
			cmd := layersCommand(t)
			if err := cmd.ParseFlags(tc.flags); err != nil {
				t.Fatalf("parse flags %v: %v", tc.flags, err)
			}
			gen, err := pipelineOptions(cmd, cfg)
			if err != nil {
				t.Fatalf("pipelineOptions: %v", err)
			}
			tc.check(t, gen)
		})
	}
}

// TestConfigHarnessShowsInPassTimings closes the acceptance loop: a
// config-set harness surfaces in the pass states that `letsreview layers`
// prints (printPassTimings renders these same Harness/Model fields), using
// the real NewPipeline state machine so no harness CLIs need installing.
func TestConfigHarnessShowsInPassTimings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), `
[harness]
name  = "agy"
model = "cfg-shared-model"

[harness.security]
name  = "codex"
model = "cfg-security-model"
`)
	repo := t.TempDir()
	loaded, err := config.Load(repo)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	gen, err := pipelineOptions(layersCommand(t), &loaded)
	if err != nil {
		t.Fatalf("pipelineOptions: %v", err)
	}

	states := layergen.NewPipeline(gen).Snapshot().Passes
	if len(states) != 4 {
		t.Fatalf("expected 4 pass states, got %d", len(states))
	}
	for _, ps := range states {
		wantHarness, wantModel := "agy", "cfg-shared-model"
		if ps.Name == layergen.PassSecurity {
			wantHarness, wantModel = "codex", "cfg-security-model"
		}
		if ps.Harness != wantHarness || ps.Model != wantModel {
			t.Errorf("pass %s shows %s/%s, want %s/%s from config", ps.Name, ps.Harness, ps.Model, wantHarness, wantModel)
		}
	}
}

func TestPipelineOptionsInvalidTimeoutFromConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), "[harness]\ntimeout = \"soon\"\n")
	repo := t.TempDir()
	loaded, err := config.Load(repo)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	_, err = pipelineOptions(layersCommand(t), &loaded)
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected invalid [harness] timeout error, got %v", err)
	}
}

func TestResolveAddrPrecedence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), globalConfigTOML)
	repo := t.TempDir()
	writeConfig(t, filepath.Join(repo, ".letsreview", "config.toml"), projectConfigTOML)
	loaded, err := config.Load(repo)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// The fixture also pins the db-path config tier (~ expanded); the env
	// and default tiers for [db] live in internal/store's own resolution.
	if loaded.DB.Path != filepath.Join(home, "p.db") {
		t.Errorf("db path = %q, want expanded project value", loaded.DB.Path)
	}

	root := newRootCmd(context.Background())
	if got := resolveAddr(root, &loaded); got != "127.0.0.1:40002" {
		t.Errorf("addr = %q, want project config value", got)
	}
	if err := root.ParseFlags([]string{"--addr", "127.0.0.1:40003"}); err != nil {
		t.Fatalf("parse flags: %v", err)
	}
	if got := resolveAddr(root, &loaded); got != "127.0.0.1:40003" {
		t.Errorf("addr = %q, want explicit flag over config", got)
	}

	// No config anywhere: the built-in default applies. Fresh command so
	// the --addr parsed above does not count as set.
	t.Setenv("HOME", t.TempDir())
	var zero config.Config
	if got := resolveAddr(newRootCmd(context.Background()), &zero); got != defaultAddr {
		t.Errorf("addr = %q, want built-in default %s", got, defaultAddr)
	}
}

// ---- letsreview init ----

// buildBinary compiles the repo's letsreview binary for the init e2e tests.
func buildBinary(t *testing.T, dir string) string {
	t.Helper()
	bin := filepath.Join(dir, "letsreview")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build letsreview: %v\n%s", err, out)
	}
	return bin
}

// runInitBinary runs the built binary with cwd=dir and HOME=home, returning
// combined output and the exit code — the way a user's shell would.
func runInitBinary(t *testing.T, bin, dir, home string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+home)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("run %v: %v", args, err)
	}
	return out.String(), code
}

// gitInitRepo seeds a fixture repository. Test setup only — the app itself
// never runs git init (AGENTS hard rule); this merely creates the
// environment `letsreview init` documents.
func gitInitRepo(t *testing.T, dir string) {
	t.Helper()
	out, err := exec.Command("git", "init", "-q", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("git init %s: %v\n%s", dir, err, out)
	}
}

// TestInitEndToEnd drives the built binary through the init contract: a
// fresh project write, the refuse-without-force path, --force, the -g
// global write with HOME overridden (ignoring the repo argument), the
// non-repo refusal, the help line, and a final config.Load round-trip
// proving the written template parses under the strict decoder.
func TestInitEndToEnd(t *testing.T) {
	bin := buildBinary(t, t.TempDir())
	home := t.TempDir()
	repo := t.TempDir()
	gitInitRepo(t, repo)
	nowhere := t.TempDir() // deliberately not a git repo
	projectConfig := filepath.Join(repo, ".letsreview", "config.toml")

	// Fresh write: exit 0, prints the path, byte-identical template.
	out, code := runInitBinary(t, bin, repo, home, "init")
	if code != 0 {
		t.Fatalf("init exit = %d, output:\n%s", code, out)
	}
	if !strings.Contains(out, projectConfig) {
		t.Errorf("init output %q must name the written path", out)
	}
	raw, err := os.ReadFile(projectConfig)
	if err != nil {
		t.Fatalf("read project config: %v", err)
	}
	if string(raw) != config.DefaultTOML() {
		t.Error("project config must be byte-identical to DefaultTOML()")
	}

	// Second run refuses: exit 1 naming the path and the --force hint.
	out, code = runInitBinary(t, bin, repo, home, "init")
	if code != 1 {
		t.Fatalf("second init exit = %d, want 1, output:\n%s", code, out)
	}
	if !strings.Contains(out, projectConfig) || !strings.Contains(out, "--force") {
		t.Errorf("refusal output %q must name the path and hint at --force", out)
	}

	// --force overwrites, even over user edits.
	if err := os.WriteFile(projectConfig, []byte("[server]\naddr = \"127.0.0.1:60000\"\n"), 0o644); err != nil {
		t.Fatalf("edit config: %v", err)
	}
	out, code = runInitBinary(t, bin, repo, home, "init", "--force")
	if code != 0 {
		t.Fatalf("init --force exit = %d, output:\n%s", code, out)
	}
	raw, err = os.ReadFile(projectConfig)
	if err != nil {
		t.Fatalf("read config after force: %v", err)
	}
	if string(raw) != config.DefaultTOML() {
		t.Error("init --force must restore DefaultTOML()")
	}

	// -g writes the global file under the overridden HOME, outside any git
	// repo, and ignores the repo argument.
	globalConfig := filepath.Join(home, ".letsreview", "config.toml")
	out, code = runInitBinary(t, bin, nowhere, home, "init", "-g", repo)
	if code != 0 {
		t.Fatalf("init -g exit = %d, output:\n%s", code, out)
	}
	if !strings.Contains(out, globalConfig) {
		t.Errorf("init -g output %q must name the global path", out)
	}
	raw, err = os.ReadFile(globalConfig)
	if err != nil {
		t.Fatalf("read global config: %v", err)
	}
	if string(raw) != config.DefaultTOML() {
		t.Error("global config must be byte-identical to DefaultTOML()")
	}

	// Never-overwrite applies to the global file too.
	out, code = runInitBinary(t, bin, nowhere, home, "init", "--global")
	if code != 1 || !strings.Contains(out, "--force") {
		t.Fatalf("global re-init exit = %d, want 1 with --force hint, output:\n%s", code, out)
	}

	// init inside a non-repo errors instead of dropping a stray config.
	out, code = runInitBinary(t, bin, nowhere, home, "init")
	if code != 1 || !strings.Contains(out, "not a git repository") {
		t.Fatalf("non-repo init exit = %d, want 1 with not-a-repo error, output:\n%s", code, out)
	}

	// Help lists the documented usage line.
	out, code = runInitBinary(t, bin, repo, home, "init", "--help")
	if code != 0 || !strings.Contains(out, "init [-g|--global] [--force] [<repo>]") {
		t.Fatalf("init --help exit = %d, usage line missing from:\n%s", code, out)
	}

	// Round-trip: both written files decode cleanly through the strict
	// loader with the redirected HOME (global present, project wins).
	t.Setenv("HOME", home)
	cfg, err := config.Load(repo)
	if err != nil {
		t.Fatalf("config.Load on written config: %v", err)
	}
	if cfg.Server.Addr != "127.0.0.1:55492" ||
		cfg.DB.Path != filepath.Join(home, ".letsreview", "letsreview.db") ||
		cfg.Harness.Name != "agy" || cfg.Harness.Model != "gemini-3.8-flash-low" ||
		cfg.Harness.Timeout != "30m" || cfg.SecondOpinion.Mode != "off" {
		t.Errorf("loaded config = %+v, want the documented defaults", cfg)
	}
}

// TestInitCommandIsWired pins the cobra surface: the init subcommand exists
// with the documented usage line and the -g/--global and --force flags.
func TestInitCommandIsWired(t *testing.T) {
	rootCmd := newRootCmd(context.Background())
	var initCmd *cobra.Command
	for _, cmd := range rootCmd.Commands() {
		if cmd.Name() == "init" {
			initCmd = cmd
			break
		}
	}
	if initCmd == nil {
		t.Fatal("expected init subcommand")
	}
	if initCmd.Use != "init [-g|--global] [--force] [<repo>]" {
		t.Errorf("init usage = %q, want the documented form", initCmd.Use)
	}
	global := initCmd.Flags().Lookup("global")
	if global == nil || global.Shorthand != "g" {
		t.Error("init must define -g/--global")
	}
	if initCmd.Flags().Lookup("force") == nil {
		t.Error("init must define --force")
	}
	if err := initCmd.Args(initCmd, []string{"a", "b"}); err == nil {
		t.Error("init must reject more than one positional argument")
	}
	if err := initCmd.Args(initCmd, []string{}); err != nil {
		t.Errorf("init must accept zero args: %v", err)
	}
}

// makeSweepRepo builds the deterministic fixture repo the sweep tests
// share: main with one commit, a merged branch (done), an unmerged branch
// (feature), and a branch whose ref is already deleted (gone). Tests may
// run git; the app never does.
func makeSweepRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test User")
	git("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	git("add", "main.go")
	git("commit", "-q", "-m", "initial")
	git("branch", "done")
	git("checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "feature.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write feature.go: %v", err)
	}
	git("add", "feature.go")
	git("commit", "-q", "-m", "feature work")
	git("checkout", "-q", "main")
	git("branch", "gone")
	git("branch", "-D", "gone")
	return dir
}

// seedSweepProject plants one project row plus branch/run/session/comment
// data for the three fixture branches, the way a previous server session
// would have left them.
func seedSweepProject(t *testing.T, dbPath, repo string) {
	t.Helper()
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	pid, _, err := db.UpsertProject(repo, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	for _, name := range []string{"done", "feature", "gone"} {
		branch, err := db.UpsertBranch(pid, name)
		if err != nil {
			t.Fatalf("upsert branch %s: %v", name, err)
		}
		if _, err := db.CreatePipelineRun(store.PipelineRun{
			RunID: "run-" + name, ProjectID: pid, BranchID: branch.ID, State: store.RunSuccessful,
		}); err != nil {
			t.Fatalf("create run for %s: %v", name, err)
		}
		sessionID := "session-" + name
		if _, err := db.CreateSession(store.Session{
			ID: sessionID, ProjectID: pid, BranchID: branch.ID, Mode: "working",
		}); err != nil {
			t.Fatalf("create session for %s: %v", name, err)
		}
		if _, err := db.AddComment(store.Comment{
			ID: "comment-" + name, SessionID: sessionID, BranchID: branch.ID, BranchName: name,
			ProjectID: pid, FilePath: "main.go", StartLine: 1, EndLine: 1,
			Body: "note on " + name, Source: store.CommentSourceHuman,
		}); err != nil {
			t.Fatalf("add comment for %s: %v", name, err)
		}
	}
}

// sweepCount reads one scalar count from the database file.
func sweepCount(t *testing.T, dbPath, query string, args ...any) int {
	t.Helper()
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// runSweepCLI drives `letsreview sweep` through cobra and returns stdout.
func runSweepCLI(t *testing.T, dbPath string, args ...string) string {
	t.Helper()
	root := newRootCmd(context.Background())
	root.SetArgs(append([]string{"sweep", "--db", dbPath}, args...))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	if err := root.Execute(); err != nil {
		t.Fatalf("sweep %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

// TestSweepCommandDryRunDefaultAndLive drives `letsreview sweep` end to
// end: the default is a dry run that lists candidates and deletes
// nothing; --live performs the delete with the comment detaching and
// surviving; --merged adds merged-but-present branches.
func TestSweepCommandDryRunDefaultAndLive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // no config files: the --db flag decides
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "sweep.db")
	seedSweepProject(t, dbPath, repo)

	// Default: dry run. All three candidates that qualify are reported —
	// only gone (merged done stays without --merged) — and nothing is
	// deleted.
	out := runSweepCLI(t, dbPath)
	if !strings.Contains(out, "would sweep "+repo+" gone:") {
		t.Fatalf("dry run must list the gone branch candidate, got:\n%s", out)
	}
	if strings.Contains(out, "done") || strings.Contains(out, "feature") {
		t.Fatalf("dry run must not list present branches without --merged, got:\n%s", out)
	}
	if !strings.Contains(out, "rerun with --live to delete") {
		t.Fatalf("dry run must point at --live, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM branches WHERE name IN ('done', 'feature', 'gone')`); got != 3 {
		t.Fatalf("dry run deleted branch rows: %d of 3 remain", got)
	}

	// --live: gone goes; its run and session cascade; the comment detaches
	// keeping its branch_name snapshot.
	out = runSweepCLI(t, dbPath, "--live")
	if !strings.Contains(out, fmt.Sprintf("swept %s gone: 1 runs, 1 sessions, 1 comments kept", repo)) {
		t.Fatalf("live sweep log line missing, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM branches WHERE name = 'gone'`); got != 0 {
		t.Fatalf("gone branch row must be deleted: %d left", got)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM sessions WHERE id = 'session-gone'`); got != 0 {
		t.Fatalf("gone session must cascade: %d left", got)
	}
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	var sid sql.NullString
	var bid sql.NullInt64
	var name string
	if err := db.QueryRow(`SELECT session_id, branch_id, branch_name FROM comments WHERE id = 'comment-gone'`).
		Scan(&sid, &bid, &name); err != nil {
		t.Fatalf("load detached comment: %v", err)
	}
	db.Close()
	if sid.Valid || bid.Valid || name != "gone" {
		t.Fatalf("gone comment must survive detached with its snapshot, got session=%v branch=%v name=%q", sid, bid, name)
	}

	// --live --merged: done goes too; the unmerged feature stays.
	out = runSweepCLI(t, dbPath, "--live", "--merged")
	if !strings.Contains(out, "swept "+repo+" done:") {
		t.Fatalf("merged live sweep must sweep done, got:\n%s", out)
	}
	if strings.Contains(out, "feature") {
		t.Fatalf("the unmerged feature branch must never be swept, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM branches WHERE name = 'feature'`); got != 1 {
		t.Fatalf("feature branch must survive the merged sweep: %d rows", got)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM branches WHERE name = 'done'`); got != 0 {
		t.Fatalf("merged branch must be swept with --merged: %d left", got)
	}
}

// seedPruneRuns plants one project with n terminal runs for the CLI prune
// tests: run i (oldest first) is i days older than `newestAge` days ago and
// carries a raw_output blob of rawPerRun bytes.
func seedPruneRuns(t *testing.T, dbPath, projectPath string, n, newestAge, rawPerRun int) {
	t.Helper()
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer db.Close()
	pid, _, err := db.UpsertProject(projectPath, "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("upsert project: %v", err)
	}
	branch, err := db.UpsertBranch(pid, "main")
	if err != nil {
		t.Fatalf("upsert branch: %v", err)
	}
	now := time.Now().UTC()
	for i := 0; i < n; i++ {
		age := newestAge + n - 1 - i // oldest first: run 0 is the oldest
		if _, err := db.CreatePipelineRun(store.PipelineRun{
			RunID:     fmt.Sprintf("prune-run-%03d", i),
			ProjectID: pid,
			BranchID:  branch.ID,
			State:     store.RunSuccessful,
			RawOutput: strings.Repeat("x", rawPerRun),
			CreatedAt: now.AddDate(0, 0, -age),
		}); err != nil {
			t.Fatalf("create run %d: %v", i, err)
		}
	}
}

// runPruneCLI drives `letsreview prune` through cobra and returns stdout.
// Unlike runSweepCLI it tolerates a wanted error (the refusing case).
func runPruneCLI(t *testing.T, dbPath string, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd(context.Background())
	root.SetArgs(append([]string{"prune", "--db", dbPath}, args...))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.Execute()
	return out.String(), err
}

// TestPruneCommandDryRunDefaultAndLive drives `letsreview prune` end to
// end: the default is a dry run with per-project candidate counts and no
// deletes; --live performs them and leaves exactly the kept rows.
func TestPruneCommandDryRunDefaultAndLive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // no config files: the --db flag decides
	dbPath := filepath.Join(t.TempDir(), "prune.db")
	seedPruneRuns(t, dbPath, "/repos/prune-cli", 25, 76, 0) // all 76..100 days old

	// Default: dry run. Five stale runs past the newest-20 are reported;
	// nothing is deleted.
	out, err := runPruneCLI(t, dbPath)
	if err != nil {
		t.Fatalf("prune dry run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "would prune /repos/prune-cli: 5 of 25 run(s) deleted, 20 kept") {
		t.Fatalf("dry run must list the candidate counts, got:\n%s", out)
	}
	if !strings.Contains(out, "5 run(s) would be pruned; rerun with --live to delete") {
		t.Fatalf("dry run summary missing, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs`); got != 25 {
		t.Fatalf("dry run deleted rows: %d of 25 remain", got)
	}

	// --live performs exactly the reported deletes.
	out, err = runPruneCLI(t, dbPath, "--live")
	if err != nil {
		t.Fatalf("prune live: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pruned /repos/prune-cli: 5 of 25 run(s) deleted, 20 kept") {
		t.Fatalf("live log line missing, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs`); got != 20 {
		t.Fatalf("live prune left %d runs, want 20", got)
	}
	// The newest survive, the oldest go.
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs WHERE run_id = 'prune-run-000'`); got != 0 {
		t.Fatal("oldest run must be pruned live")
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs WHERE run_id = 'prune-run-024'`); got != 1 {
		t.Fatal("newest run must survive the live prune")
	}
}

// --keep and --days override the shipped 20/30 defaults.
func TestPruneCommandKeepDaysOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "prune-override.db")
	// Ten runs, all 40..49 days old: beyond any small keep window.
	seedPruneRuns(t, dbPath, "/repos/prune-override", 10, 40, 0)

	out, err := runPruneCLI(t, dbPath, "--live", "--keep", "3", "--days", "10")
	if err != nil {
		t.Fatalf("prune --keep --days: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pruned /repos/prune-override: 7 of 10 run(s) deleted, 3 kept") {
		t.Fatalf("override log line missing, got:\n%s", out)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs`); got != 3 {
		t.Fatalf("runs after override prune = %d, want 3", got)
	}

	// A policy that would delete every run is refused.
	dbPath2 := filepath.Join(t.TempDir(), "prune-refused.db")
	seedPruneRuns(t, dbPath2, "/repos/prune-refused", 5, 40, 0)
	out, err = runPruneCLI(t, dbPath2, "--live", "--keep", "0", "--days", "0")
	if err == nil {
		t.Fatalf("keep=0 days=0 must be refused, got:\n%s", out)
	}
	if !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("refusal must name the reason, got: %v", err)
	}
	if got := sweepCount(t, dbPath2, `SELECT COUNT(*) FROM pipeline_runs`); got != 5 {
		t.Fatalf("refused prune must delete nothing: %d of 5 remain", got)
	}
}

// --vacuum after a live prune reclaims the freed space: the reported file
// size shrinks when the deleted rows carried real bytes.
func TestPruneCommandVacuumReclaimsSize(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dbPath := filepath.Join(t.TempDir(), "prune-vacuum.db")
	// 25 runs x 256 KiB raw_output; the live prune drops the 5 oldest.
	seedPruneRuns(t, dbPath, "/repos/prune-vacuum", 25, 76, 256<<10)

	out, err := runPruneCLI(t, dbPath, "--live", "--vacuum")
	if err != nil {
		t.Fatalf("prune --vacuum: %v\n%s", err, out)
	}
	if !strings.Contains(out, "pruned /repos/prune-vacuum: 5 of 25 run(s) deleted, 20 kept") {
		t.Fatalf("prune log line missing, got:\n%s", out)
	}
	re := regexp.MustCompile(`vacuumed \S+: (\d+) bytes -> (\d+) bytes`)
	m := re.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("vacuum report missing or unparsable, got:\n%s", out)
	}
	before, _ := strconv.ParseInt(m[1], 10, 64)
	after, _ := strconv.ParseInt(m[2], 10, 64)
	if after >= before {
		t.Fatalf("vacuum must shrink the file: %d -> %d bytes", before, after)
	}
	if got := sweepCount(t, dbPath, `SELECT COUNT(*) FROM pipeline_runs`); got != 20 {
		t.Fatalf("vacuum prune left %d runs, want 20", got)
	}
}

// runSweepCLIErr drives `letsreview sweep` like runSweepCLI but tolerates a
// wanted error (the single-owner refusal case).
func runSweepCLIErr(t *testing.T, dbPath string, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd(context.Background())
	root.SetArgs(append([]string{"sweep", "--db", dbPath}, args...))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.Execute()
	return out.String(), err
}

// TestSweepAndPruneRefuseLockedDatabase pins the single-owner semantics:
// while a letsreview server owns the review database, sweep and prune must
// fail fast with the store's lock error — dry run included, since even
// opening the file is refused. The server's live data is the source of
// truth; the operator stops the server or joins it with `letsreview -a
// <addr>` instead of writing behind its back. After the owner releases the
// database both commands work again.
func TestSweepAndPruneRefuseLockedDatabase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home) // no config files: the --db flag decides
	dbPath := filepath.Join(t.TempDir(), "owned.db")
	seedPruneRuns(t, dbPath, "/repos/locked", 3, 40, 0) // seeds and closes; reopen as the "server"

	owner, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("owner open: %v", err)
	}
	defer owner.Close()

	// sweep, dry run and --live alike, is refused while the owner runs.
	for _, args := range [][]string{nil, {"--live"}} {
		_, err := runSweepCLIErr(t, dbPath, args...)
		if !errors.Is(err, store.ErrDatabaseLocked) {
			t.Fatalf("sweep %v must fail with ErrDatabaseLocked while a server owns the db, got %v", args, err)
		}
	}
	// prune likewise — including the dry run.
	_, err = runPruneCLI(t, dbPath)
	if !errors.Is(err, store.ErrDatabaseLocked) {
		t.Fatalf("prune dry run must fail with ErrDatabaseLocked while a server owns the db, got %v", err)
	}
	if !strings.Contains(err.Error(), "database in use") {
		t.Fatalf("refusal must describe the conflict, got: %v", err)
	}

	// The owner's data is untouched by the refused commands.
	var runs int
	if err := owner.QueryRow(`SELECT COUNT(*) FROM pipeline_runs`).Scan(&runs); err != nil {
		t.Fatalf("count runs via owner: %v", err)
	}
	if runs != 3 {
		t.Fatalf("refused commands must not touch the data: %d runs, want 3", runs)
	}

	// Once the owner (the server) is gone, both commands work again.
	if err := owner.Close(); err != nil {
		t.Fatalf("owner close: %v", err)
	}
	if _, err := runSweepCLIErr(t, dbPath); err != nil {
		t.Fatalf("sweep after owner released: %v", err)
	}
	if out, err := runPruneCLI(t, dbPath); err != nil {
		t.Fatalf("prune dry run after owner released: %v\n%s", err, out)
	}
}

// TestIsLoopbackHost pins the loopback classification behind the --allow-remote
// gate: the whole 127.0.0.0/8 range, ::1, the v4-mapped ::ffff:127.x form and
// the localhost literal are loopback; wildcard and every other address are
// not. Only resolver-free inputs are tested so the suite stays offline.
func TestIsLoopbackHost(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"127.0.0.1", true},
		{"127.8.8.8", true}, // whole 127.0.0.0/8, not just .1
		{"::1", true},
		{"::ffff:127.0.0.1", true}, // v4-mapped
		{"localhost", true},
		{"", false},            // wildcard bind ":port"
		{"0.0.0.0", false},     // wildcard bind
		{"::", false},          // wildcard bind
		{"192.168.1.5", false}, // LAN
		{"10.0.0.2", false},
		{"::2", false},
		{"::ffff:192.168.1.5", false},
	}
	for _, tc := range cases {
		if got := isLoopbackHost(tc.host); got != tc.want {
			t.Errorf("isLoopbackHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
	// Malformed bind targets are refused before the loopback question
	// matters.
	if _, err := isLoopbackBind("127.0.0.1"); err == nil {
		t.Error("isLoopbackBind without a port must error")
	}
}

// TestRootCommandRefusesNonLoopbackBind drives the real root command: a
// non-loopback -a is rejected at startup with an actionable error, and the
// flag exists for the explicit opt-in.
func TestRootCommandRefusesNonLoopbackBind(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no config files: the flag alone decides
	rootCmd := newRootCmd(context.Background())
	rootCmd.SetArgs([]string{"--addr", "0.0.0.0:59991", t.TempDir()})
	var stdout bytes.Buffer
	rootCmd.SetOut(&stdout)
	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected refusal for non-loopback bind")
	}
	if !strings.Contains(err.Error(), "loopback") || !strings.Contains(err.Error(), "--allow-remote") {
		t.Fatalf("refusal must name the problem and the opt-in, got: %v", err)
	}

	// The flag itself is registered so the documented opt-in parses.
	rootCmd = newRootCmd(context.Background())
	if err := rootCmd.ParseFlags([]string{"--allow-remote"}); err != nil {
		t.Fatalf("--allow-remote flag must parse: %v", err)
	}

	// A loopback bind sails past the check (this repo path is bogus, so the
	// command still fails — but on the repo, not the bind).
	rootCmd = newRootCmd(context.Background())
	rootCmd.SetArgs([]string{"--addr", "127.0.0.1:59991", filepath.Join(t.TempDir(), "missing-repo")})
	rootCmd.SetOut(&stdout)
	if err := rootCmd.Execute(); err != nil && strings.Contains(err.Error(), "loopback") {
		t.Fatalf("loopback bind must not trip the bind check, got: %v", err)
	}
}
