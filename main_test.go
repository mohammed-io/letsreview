package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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

func TestProjectIDUsesMD5OfAbsolutePath(t *testing.T) {
	got := projectID("/tmp/example")
	want := "89a35363ec8de7131a16c2ed7419999a"
	if got != want {
		t.Fatalf("expected md5 project id %q, got %q", want, got)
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
