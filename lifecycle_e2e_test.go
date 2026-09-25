package main

// Lifecycle end-to-end tests: the built binary under real signals.
//
//  1. SIGTERM with a live pipeline: the harness process group is gone, the
//     run row lands errored, the pid entry is removed, and a second start
//     reports the failure.
//  2. SIGKILL: the stale 'running' row survives the crash and the next
//     boot recovers it to 'errored: interrupted by server restart'.
//
// Both drive a fake never-finishing harness script so the pipeline is
// observably mid-run, and both bind spare loopback ports (never 55492).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/store"
)

// reserveAddr hands out a spare loopback address: bound once to pick a free
// port, then closed for the server under test to take.
func reserveAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("release port: %v", err)
	}
	return addr
}

// gitIn runs one git setup command in dir.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// makeDirtyRepo seeds a committed file and then modifies it, so the review
// diff is non-empty and the boot pipeline starts for real.
func makeDirtyRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q")
	gitIn(t, repo, "config", "user.email", "test@example.com")
	gitIn(t, repo, "config", "user.name", "Test User")
	gitIn(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "initial")
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\nfunc added() bool { return true }\n"), 0o644); err != nil {
		t.Fatalf("write changed file: %v", err)
	}
	return repo
}

// hangHarness writes a never-finishing fake agent. The name carries "agy"
// so the capability gate accepts it; the temp path doubles as a unique
// process-list marker.
func hangHarness(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hang-agy.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// startServerBinary launches the built binary as a detached server process
// with an isolated HOME (pid file lands there, not in the user's).
func startServerBinary(t *testing.T, bin, repo, addr, home, db string, extra ...string) *exec.Cmd {
	t.Helper()
	args := append([]string{repo, "--addr", addr, "--db", db}, extra...)
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "HOME="+home)
	cmd.Dir = repo
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start letsreview: %v", err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		if t.Failed() {
			t.Logf("letsreview (%s) output:\n%s", addr, out.String())
		}
	})
	return cmd
}

// pollEndpoint polls a JSON endpoint until want holds or the timeout fires.
func pollEndpoint(t *testing.T, url string, timeout time.Duration, want func(body map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last map[string]any
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			var body map[string]any
			err = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if err == nil {
				last = body
				if want(body) {
					return body
				}
			} else {
				lastErr = err
			}
		} else {
			lastErr = err
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatalf("endpoint %s never satisfied: last=%v err=%v", url, last, lastErr)
	return nil
}

func healthURL(addr string) string { return "http://" + addr + "/api/health" }

func pipelineURL(addr, repo string) string {
	return fmt.Sprintf("http://%s/api/projects/%s/change-stack/pipeline", addr, projectID(repo))
}

func overallOf(status map[string]any) string {
	overall, _ := status["overall"].(string)
	return overall
}

// waitProcessExit waits for the process to terminate, returning its exit code.
func waitProcessExit(t *testing.T, cmd *exec.Cmd, timeout time.Duration) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		return cmd.ProcessState.ExitCode()
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		t.Fatalf("process %d did not exit within %v", cmd.Process.Pid, timeout)
		return -1
	}
}

// processesMatching counts live processes whose command line contains the
// marker (the fake harness's script path is unique per test).
func processesMatching(t *testing.T, marker string) int {
	t.Helper()
	out, err := exec.Command("ps", "-Ao", "args=").CombinedOutput()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, marker) {
			n++
		}
	}
	return n
}

// pidPathUnder returns the pid file location for an isolated HOME.
func pidPathUnder(home string) string {
	return filepath.Join(home, ".local", "share", "letsreview", "server.pid")
}

// TestStopServerSignalsProcessAndWaits proves the stop flow really waits
// for the signaled process (its target is never a child, so reaping via
// Wait is impossible) and cleans the file when nothing live remains.
func TestStopServerSignalsProcessAndWaits(t *testing.T) {
	pidPath := filepath.Join(t.TempDir(), "server.pid")
	origPidFilePath := pidFilePath
	pidFilePath = func() string { return pidPath }
	defer func() { pidFilePath = origPidFilePath }()

	target := exec.Command("sleep", "30")
	if err := target.Start(); err != nil {
		t.Fatalf("start sleep target: %v", err)
	}
	go target.Wait() // reap promptly: a zombie still counts as alive for signal 0
	if err := appendPIDFile(pidPath, target.Process.Pid, "127.0.0.1:59999"); err != nil {
		t.Fatalf("append pid: %v", err)
	}

	started := time.Now()
	var stdout bytes.Buffer
	if err := stopServer(&stdout); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if isProcessAlive(target.Process.Pid) {
		t.Fatal("target still alive after stop")
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("stop blocked %v; expected a quick exit after the signal", elapsed)
	}
	if !strings.Contains(stdout.String(), "stopped") {
		t.Fatalf("expected a stopped line, got %q", stdout.String())
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatal("pid file should be removed once nothing live remains")
	}
}

// TestServerSIGTERMGracefulShutdown is the SIGTERM acceptance: with a live
// pipeline running a real harness child, SIGTERM kills the harness process
// group, lands the run row errored, removes the pid entry, and exits
// cleanly; the next start reports the interrupted run as failed.
func TestServerSIGTERMGracefulShutdown(t *testing.T) {
	bin := buildBinary(t, t.TempDir())
	home := t.TempDir()
	repo := makeDirtyRepo(t)
	agent := hangHarness(t)
	db := filepath.Join(t.TempDir(), "review.db")
	addr := reserveAddr(t)

	// The layers pass is the first to run and the one we hang: --layers-bin
	// points it at the never-finishing fake harness.
	server := startServerBinary(t, bin, repo, addr, home, db, "--layers-bin", agent)
	pollEndpoint(t, healthURL(addr), 15*time.Second, func(body map[string]any) bool {
		return body["status"] == "ok"
	})
	pollEndpoint(t, pipelineURL(addr, repo), 30*time.Second, func(body map[string]any) bool {
		return overallOf(body) == "running"
	})
	if n := processesMatching(t, agent); n == 0 {
		t.Fatal("expected the fake harness process to be running before shutdown")
	}

	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM: %v", err)
	}
	if code := waitProcessExit(t, server, 25*time.Second); code != 0 {
		t.Fatalf("expected clean exit 0 after SIGTERM, got %d", code)
	}

	// The harness process group died with the server.
	if n := processesMatching(t, agent); n != 0 {
		t.Fatalf("expected harness process group gone after SIGTERM, %d still match", n)
	}
	// The pid entry was removed by the exiting server itself.
	if _, err := os.Stat(pidPathUnder(home)); !os.IsNotExist(err) {
		t.Fatal("expected the pid file entry to be removed on shutdown")
	}

	// The run row landed errored in the store.
	sdb, err := store.Open(db)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer sdb.Close()
	runs, err := sdb.ListRuns(projectID(repo), 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected the run row, err=%v rows=%d", err, len(runs))
	}
	if runs[0].State != store.RunErrored {
		t.Fatalf("expected run row errored after SIGTERM, got %q (%q)", runs[0].State, runs[0].ErrorMessage)
	}
	if runs[0].ErrorMessage == "" || runs[0].ErroredAt == nil {
		t.Fatalf("expected cancel reason and timestamp, got %+v", runs[0])
	}
	sdb.Close()

	// Second start (explicit artifacts: no auto-run) shows the interrupted
	// run instead of spinning.
	addr2 := reserveAddr(t)
	restarted := startServerBinary(t, bin, repo, addr2, home, db,
		"--layers-json", filepath.Join(t.TempDir(), "layers-output.json"),
		"--findings-json", filepath.Join(t.TempDir(), "findings-output.json"))
	defer func() {
		_ = restarted.Process.Signal(syscall.SIGTERM)
		_, _ = restarted.Process.Wait()
	}()
	status := pollEndpoint(t, pipelineURL(addr2, repo), 15*time.Second, func(body map[string]any) bool {
		return overallOf(body) == "failed"
	})
	if overallOf(status) != "failed" {
		t.Fatalf("expected restarted server to show failed, got %v", status)
	}
}

// TestServerSIGKILLRecoversOrphanRunOnRestart is the orphan-recovery
// acceptance: SIGKILL leaves the run row 'running' in the database; the
// next boot repairs it to errored with the restart message before serving.
func TestServerSIGKILLRecoversOrphanRunOnRestart(t *testing.T) {
	bin := buildBinary(t, t.TempDir())
	home := t.TempDir()
	repo := makeDirtyRepo(t)
	agent := hangHarness(t)
	db := filepath.Join(t.TempDir(), "review.db")
	addr := reserveAddr(t)

	server := startServerBinary(t, bin, repo, addr, home, db, "--layers-bin", agent)
	pollEndpoint(t, healthURL(addr), 15*time.Second, func(body map[string]any) bool {
		return body["status"] == "ok"
	})
	pollEndpoint(t, pipelineURL(addr, repo), 30*time.Second, func(body map[string]any) bool {
		return overallOf(body) == "running"
	})

	if err := server.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("send SIGKILL: %v", err)
	}
	if code := waitProcessExit(t, server, 10*time.Second); code != -1 {
		t.Fatalf("expected signal death (-1), got %d", code)
	}

	// The crashed process left the row running: prove it before the restart.
	sdb, err := store.Open(db)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	runs, err := sdb.ListRuns(projectID(repo), 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected the crashed run row, err=%v rows=%d", err, len(runs))
	}
	if runs[0].State != store.RunRunning {
		t.Fatalf("expected the row to survive SIGKILL as running, got %q", runs[0].State)
	}
	sdb.Close()

	// Restart on the same database: the orphan run is repaired before
	// serving, so the UI sees a failed run instead of a spinner.
	addr2 := reserveAddr(t)
	restarted := startServerBinary(t, bin, repo, addr2, home, db,
		"--layers-json", filepath.Join(t.TempDir(), "layers-output.json"),
		"--findings-json", filepath.Join(t.TempDir(), "findings-output.json"))
	defer func() {
		_ = restarted.Process.Signal(syscall.SIGTERM)
		_, _ = restarted.Process.Wait()
	}()
	pollEndpoint(t, pipelineURL(addr2, repo), 15*time.Second, func(body map[string]any) bool {
		return overallOf(body) == "failed"
	})

	// Stop the restarted server before inspecting the store: the review
	// database is single-owner, so a second opener is refused while it
	// runs (stop the server or join it — the exact operator flow).
	_ = restarted.Process.Signal(syscall.SIGTERM)
	if code := waitProcessExit(t, restarted, 25*time.Second); code != 0 {
		t.Fatalf("expected clean exit 0 after restart SIGTERM, got %d", code)
	}

	// The row itself carries the restart message.
	sdb2, err := store.Open(db)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer sdb2.Close()
	runs, err = sdb2.ListRuns(projectID(repo), 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected the recovered run row, err=%v rows=%d", err, len(runs))
	}
	if runs[0].State != store.RunErrored {
		t.Fatalf("expected recovered run errored, got %q", runs[0].State)
	}
	if runs[0].ErrorMessage != "interrupted by server restart" {
		t.Fatalf("expected restart message, got %q", runs[0].ErrorMessage)
	}
}
