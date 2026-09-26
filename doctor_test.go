package main

// Doctor, status and logging-init tests. The doctor checks are exercised
// through cobra (the same path a user types) against temp fixtures; the
// harness probes run against a fake bin dir so the tests never depend on
// which agent CLIs the development machine happens to have.

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/server"
	"github.com/mohammed-io/letsreview/internal/store"
)

// runDoctorCLI drives an arbitrary root command through cobra and returns
// stdout plus the Execute error (doctor reports failures via errSilent).
func runDoctorCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd(context.Background())
	root.SetArgs(args)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	err := root.Execute()
	return out.String(), err
}

// deadAddr returns a 127.0.0.1 address whose listener is already closed:
// dialing it is refused instantly, standing in for "no server running"
// without touching the default port.
func deadAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve dead port: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close reserved port: %v", err)
	}
	return addr
}

// fakeBinDir builds a PATH directory holding only a git symlink (the
// environment check needs real git) plus any extra scripts the caller
// writes, so harness discovery is fully controlled by the test.
func fakeBinDir(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("host git required for doctor tests: %v", err)
	}
	if err := os.Symlink(gitPath, filepath.Join(dir, "git")); err != nil {
		t.Fatalf("symlink git: %v", err)
	}
	for name, body := range scripts {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

const agyVersionScript = "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"agy 1.2.8 fake\"; exit 0; fi\nexit 0\n"

// A clean machine — empty HOME, a PATH without harnesses, no server —
// must name every missing piece on its own FAIL line and exit non-zero.
func TestDoctorCleanMachineNamesMissingPieces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBinDir(t, nil))

	out, err := runDoctorCLI(t, "doctor", "-a", deadAddr(t))
	if err == nil {
		t.Fatalf("doctor on a clean machine must fail, got success:\n%s", out)
	}
	for _, want := range []string{
		"config",
		"not found at " + filepath.Join(home, ".letsreview", "config.toml"),
		"harness agy",
		"not found in PATH",
		"server",
		"no letsreview server answering at",
		"check(s) failed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q, got:\n%s", want, out)
		}
	}
	if !strings.Contains(out, "letsreview init -g") {
		t.Fatalf("missing config must carry the init hint, got:\n%s", out)
	}
}

// A healthy temp setup — config file, initialized database, fake harness
// on PATH, live /api/health — passes every check and exits 0.
func TestDoctorHealthySetupPasses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), "[harness]\nname = \"agy\"\n")
	t.Setenv("PATH", fakeBinDir(t, map[string]string{"agy": agyVersionScript}))

	dbPath := filepath.Join(t.TempDir(), "healthy.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("initialize store: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer health.Close()

	out, err := runDoctorCLI(t, "doctor", "--db", dbPath, "-a", strings.TrimPrefix(health.URL, "http://"))
	if err != nil {
		t.Fatalf("doctor on a healthy setup must pass, got error %v:\n%s", err, out)
	}
	for _, want := range []string{
		"config",
		"global config parsed",
		"database",
		"schema v",
		"(accepted by this binary)",
		"lock acquired (no other holder)",
		"size on disk",
		"harness agy",
		"agy 1.2.8 fake",
		"server",
		"running at " + strings.TrimPrefix(health.URL, "http://"),
		"environment",
		"doctor: all checks passed",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q, got:\n%s", want, out)
		}
	}
}

// Doctor against a database a live owner (the server) holds must FAIL the
// database check naming the holder pid and the join hint — the
// ErrDatabaseLocked path — while the rest of the report still runs.
func TestDoctorLockedDatabaseNamesHolderPID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBinDir(t, nil))

	dbPath := filepath.Join(t.TempDir(), "owned.db")
	seedPruneRuns(t, dbPath, "/repos/locked", 1, 0, 0) // seeds and closes

	owner, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("owner open: %v", err)
	}
	defer owner.Close()

	out, err := runDoctorCLI(t, "doctor", "--db", dbPath, "-a", deadAddr(t))
	if err == nil {
		t.Fatalf("doctor must fail while the database is locked, got success:\n%s", out)
	}
	for _, want := range []string{
		"database",
		"locked by pid",
		"database in use",
		"single-owner",
		"join it with",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("locked-database report missing %q, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "(accepted by this binary)") && !strings.Contains(out, "held by") {
		t.Fatalf("locked database must not be reported as version-checked, got:\n%s", out)
	}

	// The refused doctor never disturbed the owner's data.
	var runs int
	if err := owner.QueryRow(`SELECT COUNT(*) FROM pipeline_runs`).Scan(&runs); err != nil {
		t.Fatalf("count runs via owner: %v", err)
	}
	if runs != 1 {
		t.Fatalf("doctor must not touch a locked database: %d runs, want 1", runs)
	}
}

// A missing harness must name the config file that set it — the project
// file wins over the global one in the wording — and second-opinion pairs
// are checked too, labeled as such.
func TestDoctorHarnessFailureNamesConfigSource(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	global := filepath.Join(home, ".letsreview", "config.toml")
	if err := os.MkdirAll(filepath.Dir(global), 0o700); err != nil {
		t.Fatal(err)
	}
	globalTOML := `
[harness]
name = "globalmiss"

[second_opinion.security]
name  = "secmiss"
model = "m"
`
	if err := os.WriteFile(global, []byte(globalTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	project := filepath.Join(repo, ".letsreview", "config.toml")
	if err := os.MkdirAll(filepath.Dir(project), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte("[harness.review]\nname = \"projmiss\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBinDir(t, nil))

	out, err := runDoctorCLI(t, "doctor", repo, "-a", deadAddr(t))
	if err == nil {
		t.Fatalf("doctor must fail when configured harnesses are missing:\n%s", out)
	}
	for _, want := range []string{
		`harness projmiss`,
		"set in " + project + " but not found in PATH",
		`harness globalmiss`,
		"set in " + global + " but not found in PATH",
		`harness secmiss (second opinion)`,
		"set in " + global + " but not found in PATH",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q, got:\n%s", want, out)
		}
	}
}

// The report uses a green check for passing checks and a red cross for
// failing ones when stdout is a terminal (character device) and NO_COLOR
// is unset; plain writers get plain output.
func TestDoctorColorMarks(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	if !doctorColorEnabled(mustDevNull(t)) {
		t.Fatal("/dev/null is a character device: color expected")
	}
	t.Setenv("NO_COLOR", "1")
	if doctorColorEnabled(mustDevNull(t)) {
		t.Fatal("NO_COLOR must disable color")
	}
	if doctorColorEnabled(&bytes.Buffer{}) {
		t.Fatal("non-file writers must not get color")
	}
	t.Setenv("NO_COLOR", "")

	var out bytes.Buffer
	rep2 := &doctorReport{out: &out, color: true}
	rep2.add(doctorCheck{name: "ok", ok: true})
	rep2.add(doctorCheck{name: "bad"})
	if !strings.Contains(out.String(), "\x1b[32m✓") || !strings.Contains(out.String(), "\x1b[31m✗") {
		t.Fatalf("colored marks missing, got:\n%s", out.String())
	}
	plain := &doctorReport{out: &out}
	plain.add(doctorCheck{name: "plain", ok: true})
	if strings.Contains(out.String(), "\x1b[") && !strings.Contains(out.String(), "plain") {
		t.Fatalf("plain report unexpectedly colored")
	}
}

func mustDevNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	return f
}

// A harness found on PATH always passes the check: when it does not answer
// --version within the probe budget, the version is reported as unknown
// instead of failing the check. The budget is a package variable, so the
// case is deterministic (the fake bin sleeps far past it) and fast.
func TestDoctorHarnessTimeoutStillPasses(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prev := harnessProbeBudget
	harnessProbeBudget = 300 * time.Millisecond
	t.Cleanup(func() { harnessProbeBudget = prev })
	writeConfig(t, filepath.Join(home, ".letsreview", "config.toml"), "[harness]\nname = \"slowbin\"\n")
	t.Setenv("PATH", fakeBinDir(t, map[string]string{
		// /bin/sleep by absolute path: the fake PATH holds only this dir.
		"slowbin": "#!/bin/sh\n/bin/sleep 2\necho \"slowbin 1.0\"\n",
	}))

	out, err := runDoctorCLI(t, "doctor", "--db", filepath.Join(t.TempDir(), "harness.db"), "-a", deadAddr(t))
	if err == nil {
		t.Fatalf("server check must still fail (dead addr), got success:\n%s", out)
	}
	if !strings.Contains(out, "harness slowbin") {
		t.Fatalf("a found harness must PASS even when --version times out, got:\n%s", out)
	}
	if !strings.Contains(out, "version unknown — no response within 300ms") {
		t.Fatalf("timed-out version probe must be reported as unknown, got:\n%s", out)
	}
}

// `letsreview status` against a live server must reflect the store state
// the UI shows: project path and state, surviving branches (the boot sweep
// already removed the deleted 'gone' ref), the latest run's state, and the
// unresolved comment count.
func TestStatusCommandMatchesServerState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "status.db")
	seedSweepProject(t, dbPath, repo)

	// server.New owns and opens the store at dbPath (seeded above); its
	// boot sweep removes the deleted 'gone' branch before we query.
	app, err := server.New(repo, server.WithDBPath(dbPath))
	if err != nil {
		t.Fatalf("start server: %v", err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Fatalf("close server: %v", err)
		}
	})
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	out, err := runDoctorCLI(t, "status", "-a", addr)
	if err != nil {
		t.Fatalf("status must succeed against a live server: %v\n%s", err, out)
	}
	for _, want := range []string{
		"server " + addr + " (letsreview ",
		repo + " [active]",
		"branch done (last seen ",
		"branch feature (last seen ",
		"run successful (created ",
		"3 unresolved comment(s)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output missing %q, got:\n%s", want, out)
		}
	}
	if strings.Contains(out, "gone") {
		t.Fatalf("status must not show the swept gone branch, got:\n%s", out)
	}

	// --json emits the raw summary payload.
	out, err = runDoctorCLI(t, "status", "-a", addr, "--json")
	if err != nil {
		t.Fatalf("status --json must succeed: %v\n%s", err, out)
	}
	if !strings.Contains(out, `"path": "`) || !strings.Contains(out, `"unresolvedComments": 3`) {
		t.Fatalf("status --json missing summary fields, got:\n%s", out)
	}
}

// status with no server running is a clean, hinted error.
func TestStatusWithoutServerFailsWithHint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	_, err := runDoctorCLI(t, "status", "-a", deadAddr(t))
	if err == nil {
		t.Fatal("status without a server must fail")
	}
	if !strings.Contains(err.Error(), "cannot reach letsreview at") || !strings.Contains(err.Error(), "start one with: letsreview <repo>") {
		t.Fatalf("status must fail with the start hint, got: %v", err)
	}
}

// captureStderrMain swaps os.Stderr for a pipe around fn (the JSON log
// handler resolves os.Stderr per write, so the swap is visible to it).
func captureStderrMain(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stderr
	os.Stderr = w
	read := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(r)
		read <- string(data)
	}()
	fn()
	os.Stderr = orig
	w.Close()
	return <-read
}

// The log tiers: LETSREVIEW_LOG governs when no flag is set (error
// suppresses info lines); an explicit --log-level wins over the env and
// the emitted lines are slog JSON with level and msg fields.
func TestLogLevelEnvAndFlagTiers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("LETSREVIEW_LOG", "error")

	run := func(extra ...string) string {
		args := append([]string{"doctor", "-a", deadAddr(t)}, extra...)
		return captureStderrMain(t, func() {
			_, _ = runDoctorCLI(t, args...) // doctor's own verdict is irrelevant here
			server.Log.Info("tier probe line")
		})
	}

	if stderr := run(); strings.Contains(stderr, "tier probe line") {
		t.Fatalf("LETSREVIEW_LOG=error must suppress info lines, got:\n%s", stderr)
	}

	stderr := run("--log-level", "debug")
	if !strings.Contains(stderr, `"level":"INFO"`) || !strings.Contains(stderr, `"msg":"tier probe line"`) {
		t.Fatalf("explicit --log-level must beat LETSREVIEW_LOG and emit JSON with level/msg, got:\n%s", stderr)
	}

	// Back to the documented default: info passes without any tier set.
	t.Setenv("LETSREVIEW_LOG", "")
	stderr = run()
	if !strings.Contains(stderr, `"level":"INFO"`) || !strings.Contains(stderr, `"msg":"tier probe line"`) {
		t.Fatalf("default level must emit info lines as JSON, got:\n%s", stderr)
	}
}
