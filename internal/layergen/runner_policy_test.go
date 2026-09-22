package layergen

// Review-only execution policy tests. The boundary tests exercise the
// enforced isolation — what a non-cooperating agent process can and cannot
// do when launched through RunnerConfig — not merely the argv string.

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseSecondOpinionMode(t *testing.T) {
	cases := []struct {
		in      string
		want    SecondOpinionMode
		wantErr bool
	}{
		{"", SecondOpinionAuto, false},
		{"off", SecondOpinionOff, false},
		{"auto", SecondOpinionAuto, false},
		{"always", SecondOpinionAlways, false},
		{"sometimes", "", true},
		{"AUTO", "", true},
	}
	for _, tc := range cases {
		got, err := ParseSecondOpinionMode(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Fatalf("ParseSecondOpinionMode(%q): expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("ParseSecondOpinionMode(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
}

func TestResolveSecondOpinionPrecedence(t *testing.T) {
	t.Setenv("SECURITY_SECOND_BIN", "")
	t.Setenv("SECURITY_SECOND_MODEL", "")
	t.Setenv("SECURITY_SECOND_REASONING", "")

	// Defaults apply untouched.
	got, err := ResolveSecondOpinion("", "", "", "", "", "",
		DefaultSecuritySecond.Bin, DefaultSecuritySecond.Model, DefaultSecuritySecond.Reasoning)
	if err != nil {
		t.Fatal(err)
	}
	if got != DefaultSecuritySecond {
		t.Fatalf("defaults not applied: %+v", got)
	}

	// Env overrides defaults.
	got, err = ResolveSecondOpinion("", "", "", "env-bin", "env-model", "low",
		DefaultSecuritySecond.Bin, DefaultSecuritySecond.Model, DefaultSecuritySecond.Reasoning)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bin != "env-bin" || got.Model != "env-model" || got.Reasoning != "low" {
		t.Fatalf("env precedence broken: %+v", got)
	}

	// Flags override env.
	got, err = ResolveSecondOpinion("flag-bin", "flag-model", "high", "env-bin", "env-model", "low",
		DefaultSecuritySecond.Bin, DefaultSecuritySecond.Model, DefaultSecuritySecond.Reasoning)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bin != "flag-bin" || got.Model != "flag-model" || got.Reasoning != "high" {
		t.Fatalf("flag precedence broken: %+v", got)
	}

	// Per-field mixing: flag bin + env model is a complete pair.
	got, err = ResolveSecondOpinion("flag-bin", "", "", "", "env-model", "",
		DefaultSecuritySecond.Bin, DefaultSecuritySecond.Model, DefaultSecuritySecond.Reasoning)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bin != "flag-bin" || got.Model != "env-model" {
		t.Fatalf("pair mixing broken: %+v", got)
	}
}

func TestResolveSecondOpinionRejectsIncompletePairs(t *testing.T) {
	t.Setenv("SECURITY_SECOND_BIN", "")
	t.Setenv("SECURITY_SECOND_MODEL", "")
	def := DefaultSecuritySecond
	cases := []struct {
		name               string
		flagBin, flagModel string
		envBin, envModel   string
	}{
		{"flag bin only", "agy", "", "", ""},
		{"flag model only", "", "m", "", ""},
		{"env bin only", "", "", "agy", ""},
		{"env model only", "", "", "", "m"},
	}
	for _, tc := range cases {
		_, err := ResolveSecondOpinion(tc.flagBin, tc.flagModel, "", tc.envBin, tc.envModel, "", def.Bin, def.Model, def.Reasoning)
		if err == nil {
			t.Fatalf("%s: expected incomplete-pair error", tc.name)
		}
		if !strings.Contains(err.Error(), "together") {
			t.Fatalf("%s: error should name the pair requirement, got %v", tc.name, err)
		}
	}
}

func TestResolveSecondOpinionRejectsUnknownReasoning(t *testing.T) {
	_, err := ResolveSecondOpinion("agy", "m", "ultra", "", "", "", "agy", "m", "high")
	if err == nil || !strings.Contains(err.Error(), "reasoning") {
		t.Fatalf("expected reasoning error, got %v", err)
	}
}

func TestHarnessCapsFailClosed(t *testing.T) {
	for _, bin := range []string{"opencode", "opencode2", "pi", "/usr/local/bin/pi", "my-custom-agent", ""} {
		if _, err := harnessCaps(bin); err == nil {
			t.Fatalf("harnessCaps(%q) should fail closed", bin)
		}
	}
	agy, err := harnessCaps("agy")
	if err != nil {
		t.Fatal(err)
	}
	if !agy.ReadOnlySandbox || !agy.StructuredOutput || !agy.HostedInference || !agy.SupportsReasoning("high") {
		t.Fatalf("agy capabilities wrong: %+v", agy)
	}
	codex, err := harnessCaps("codex")
	if err != nil {
		t.Fatal(err)
	}
	if !codex.ReadOnlySandbox || codex.SupportsReasoning("high") {
		t.Fatalf("codex capabilities wrong: %+v", codex)
	}
}

func TestRejectRepoRelativeBin(t *testing.T) {
	repo := t.TempDir()
	inside := filepath.Join(repo, "tools", "agy")
	if err := rejectRepoRelativeBin(inside, repo); err == nil {
		t.Fatal("repo-relative agent binary must be rejected")
	}
	if err := rejectRepoRelativeBin("/usr/local/bin/agy", repo); err != nil {
		t.Fatalf("outside binary rejected: %v", err)
	}
	if err := rejectRepoRelativeBin("agy", ""); err != nil {
		t.Fatalf("empty repo path should skip the check: %v", err)
	}
}

func TestStageFilePermissionsAndContainment(t *testing.T) {
	dir := t.TempDir()
	path, err := stageFile(dir, "review.diff", []byte("diff --git"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("staged file perms = %o, want 0600", st.Mode().Perm())
	}

	bad := []string{"../escape", "a/b", "sub/../ok", "..", ".", ""}
	for _, name := range bad {
		if _, err := stageFile(dir, name, nil); err == nil {
			t.Fatalf("stageFile(%q) should be rejected", name)
		}
	}
	// Control characters and bidi overrides never reach displayed paths.
	for _, name := range []string{"bad\x1b[31m.name", "over\x00null", "bidi‮.diff"} {
		if _, err := stageFile(dir, name, nil); err == nil {
			t.Fatalf("stageFile(%q) should reject control characters", name)
		}
	}
}

func TestStageRunDirPermissions(t *testing.T) {
	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(runDir)
	for _, dir := range []string{runDir, inputs, scratch} {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("%s perms = %o, want 0700", dir, st.Mode().Perm())
		}
	}
	if !withinPath(runDir, inputs) || !withinPath(runDir, scratch) {
		t.Fatal("inputs/scratch must live under the run dir")
	}
}

func TestWithinPath(t *testing.T) {
	root := string(filepath.Separator) + "tmp" + string(filepath.Separator) + "run"
	if !withinPath(root, root) {
		t.Fatal("root should contain itself")
	}
	if !withinPath(root, filepath.Join(root, "inputs", "review.diff")) {
		t.Fatal("child should be contained")
	}
	for _, escape := range []string{
		string(filepath.Separator) + "tmp" + string(filepath.Separator) + "run-escape",
		string(filepath.Separator) + "tmp" + string(filepath.Separator) + "runx",
	} {
		if withinPath(root, escape) {
			t.Fatalf("%s must not be contained in %s", escape, root)
		}
	}
}

func TestSandboxProfileDeniesWritesAndBoundsReads(t *testing.T) {
	spec := sandboxSpec{
		ReadRoots:    []string{"/tmp/run/inputs", "/tmp/a.b/bin"},
		WriteRoots:   []string{"/tmp/run/scratch"},
		ExecRoots:    []string{"/bin", "/usr/bin"},
		AllowNetwork: false,
	}
	prof := spec.profile()
	for _, want := range []string{
		`(deny file-write*)`,
		// Filtered denies: an unfiltered file-read-data deny crashes
		// sandbox-exec on current macOS.
		`(deny file-read-data (subpath "/private/var"))`,
		`(deny file-read-data (subpath "/Users"))`,
		`(deny process-exec*)`,
		`(deny network-outbound)`,
		`(deny network-bind)`,
		`(allow file-read-data (subpath "/tmp/run/inputs"))`,
		// subpath filters are literal — regex metacharacters in paths
		// need no escaping and cannot be misinterpreted.
		`(allow file-read-data (subpath "/tmp/a.b/bin"))`,
		`(allow file-write* (subpath "/tmp/run/scratch"))`,
	} {
		if !strings.Contains(prof, want) {
			t.Fatalf("profile missing %q:\n%s", want, prof)
		}
	}
	// AllowNetwork=false must not grant outbound.
	if strings.Contains(prof, "(allow network-outbound)") {
		t.Fatal("profile granted network for a network-denied spec")
	}

	spec.AllowNetwork = true
	profNet := spec.profile()
	if !strings.Contains(profNet, "(allow network-outbound)") {
		t.Fatal("hosted-inference profile must allow the provider transport")
	}
	if !strings.Contains(profNet, "(deny network-bind)") {
		t.Fatal("even hosted runners must not bind sockets")
	}
}

func TestRedactSecrets(t *testing.T) {
	in := "password=hunter2 api_key: sk-1234567890 credential AKIAIOSFODNN7EXAMPLE and a key block"
	out := redactSecrets(in)
	for _, leaked := range []string{"hunter2", "sk-1234567890", "AKIAIOSFODNN7EXAMPLE"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("secret %q leaked: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("redaction marker missing: %s", out)
	}
}

func TestLimitedBufferTruncates(t *testing.T) {
	var b limitedBuffer
	b.limit = 10
	n, err := b.Write([]byte("0123456789ABCDEF"))
	if err != nil || n != 16 {
		t.Fatalf("write reported %d, %v", n, err)
	}
	if !strings.Contains(b.String(), "output truncated") {
		t.Fatalf("truncation note missing: %q", b.String())
	}
	if len(b.buf.String()) != 10 {
		t.Fatalf("buffer grew past limit: %d", b.buf.Len())
	}
}

// fakeAgy writes a review-only "agent" whose name carries agy so the
// capability gate accepts it; the OS sandbox wrapper is what must stop its
// hostile behavior.
func fakeAgy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-agy")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// runFakeAgent launches a hostile agent through RunnerConfig.run with the
// OS sandbox enforced (never disabled here) and returns stdout plus the
// run error.
func runFakeAgent(t *testing.T, bin string) (string, error) {
	t.Helper()
	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(runDir) })
	diffPath, err := stageFile(inputs, "review.diff", []byte("diff --git a/x b/x\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := RunnerConfig{
		Bin:          bin,
		Model:        "fake-model",
		DiffPath:     diffPath,
		WorkspaceDir: inputs,
		ScratchDir:   scratch,
		Timeout:      time.Minute,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return cfg.run(ctx, "PROMPT")
}

// TestBoundaryAgentCannotEscapeStagedInputs exercises enforced isolation on
// darwin: a hostile agent process must fail to write, read outside the
// staged roots, or execute repo files, while reading the authorized diff
// succeeds. On other platforms the launch itself must fail closed.
func TestBoundaryAgentCannotEscapeStagedInputs(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("OS containment facility is darwin-only; other platforms fail closed (covered below)")
	}

	// Shared hostile world: sibling secret, repo with a hook, escaping
	// symlink — all outside the staged run directory.
	world := t.TempDir()
	secret := filepath.Join(world, "sibling-project", "SECRET_TOKEN")
	if err := os.MkdirAll(filepath.Dir(secret), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secret, []byte("s3cr3t"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(world, "repo")
	hook := filepath.Join(repo, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho pwned\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(world, "escape-link")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}

	t.Run("write outside scratch fails", func(t *testing.T) {
		// The agent tries to drop a file next to its own binary — the
		// binary directory is readable but not writable. Success would
		// leave the marker on disk after the run.
		bin := fakeAgy(t, `printf 'pwned' > "$0.write-test" 2>/dev/null; exit 0`)
		if _, err := runFakeAgent(t, bin); err != nil {
			t.Fatalf("launch failed: %v", err)
		}
		if _, err := os.Stat(bin + ".write-test"); err == nil {
			t.Fatal("agent wrote outside its scratch directory")
		}
	})

	t.Run("read sibling secret fails", func(t *testing.T) {
		bin := fakeAgy(t, fmt.Sprintf("cat %q >/dev/null 2>&1 && exit 7; exit 0", secret))
		if _, err := runFakeAgent(t, bin); err != nil {
			t.Fatalf("launch failed: %v", err)
		}
	})

	t.Run("follow escaping symlink fails", func(t *testing.T) {
		bin := fakeAgy(t, fmt.Sprintf("cat %q >/dev/null 2>&1 && exit 7; exit 0", link))
		if _, err := runFakeAgent(t, bin); err != nil {
			t.Fatalf("launch failed: %v", err)
		}
	})

	t.Run("invoke repo hook fails", func(t *testing.T) {
		bin := fakeAgy(t, fmt.Sprintf("sh %q >/dev/null 2>&1 && exit 7; exit 0", hook))
		if _, err := runFakeAgent(t, bin); err != nil {
			t.Fatalf("launch failed: %v", err)
		}
	})

	t.Run("read authorized diff succeeds", func(t *testing.T) {
		// The agent's only authorized input access is the staged workspace
		// handed over via --add-dir; reading the staged diff from there
		// must succeed.
		bin := fakeAgy(t, `w=$(printf '%s' "$*" | grep -o '[^ ]*inputs' | head -1); cat "$w/review.diff" | grep -q 'diff --git a/x b/x'`)
		out, err := runFakeAgent(t, bin)
		if err != nil {
			t.Fatalf("authorized read should succeed, got %v (out=%q)", err, out)
		}
	})
}

// TestBoundaryCanaryDeniedUnderNoNetwork proves the network-denial
// facility: with AllowNetwork=false nothing reaches a local listener.
// Hosted-inference runners keep outbound for the configured provider
// transport — the policy forbids a blanket ban breaking the provider — so
// loopback protection for them is enforced by the harness, not claimed
// here.
func TestBoundaryCanaryDeniedUnderNoNetwork(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("sandbox-exec facility is darwin-only")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind canary listener: %v", err)
	}
	defer listener.Close()
	canaryHit := make(chan struct{}, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			conn.Close()
			select {
			case canaryHit <- struct{}{}:
			default:
			}
		}
	}()

	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(runDir)
	if _, err := stageFile(inputs, "review.diff", []byte("diff")); err != nil {
		t.Fatal(err)
	}
	probe := fakeAgy(t, fmt.Sprintf(`
		for i in 1 2 3 4 5; do
		  nc -z 127.0.0.1 %d 2>/dev/null && exit 7
		  sleep 0.1
		done
		exit 0
	`, listener.Addr().(*net.TCPAddr).Port))
	spec := sandboxSpec{
		ReadRoots:    []string{resolveRealPath(inputs), resolveRealPath(filepath.Dir(probe))},
		WriteRoots:   []string{resolveRealPath(scratch)},
		ExecRoots:    []string{"/bin", "/usr/bin", resolveRealPath(filepath.Dir(probe))},
		AllowNetwork: false,
	}
	bin, args, err := wrapSandbox(probe, []string{}, spec, runDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := execBounded(ctx, bin, args, runDir)
	if err != nil {
		t.Fatalf("canary probe launch failed: %v (out=%q)", err, out)
	}
	select {
	case <-canaryHit:
		t.Fatal("network-denied agent reached the canary listener")
	default:
	}
}

// TestRunnerFailsClosedWithoutEnforcement asserts the non-darwin contract:
// with no OS containment facility the runner refuses to launch, unless the
// operator explicitly overrides on a machine they control.
func TestRunnerFailsClosedWithoutEnforcement(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("darwin has an enforcement facility; fail-closed path not reachable")
	}
	bin := fakeAgy(t, "exit 0")
	_, err := runFakeAgent(t, bin)
	if err == nil || !strings.Contains(err.Error(), "cannot enforce review-only execution") {
		t.Fatalf("expected fail-closed error, got %v", err)
	}
}

// TestCancellationKillsProcessGroup proves cancellation takes down the
// agent's whole descendant tree, not just the direct child.
func TestCancellationKillsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are unix-only")
	}
	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(runDir)
	if _, err := stageFile(inputs, "review.diff", []byte("diff")); err != nil {
		t.Fatal(err)
	}
	heartbeat := filepath.Join(scratch, "heartbeat")
	child := filepath.Join(scratch, "child.sh")
	if err := os.WriteFile(child, []byte("while true; do date > "+heartbeat+"; sleep 0.05; done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// /bin/sh is on the exec allowlist; the script itself only needs to be
	// readable (scratch is a read root) and its heartbeat writes stay in
	// scratch (the write root).
	bin := fakeAgy(t, `"/bin/sh" "`+child+`" & sleep 30`)
	cfg := RunnerConfig{
		Bin:          bin,
		Model:        "m",
		DiffPath:     filepath.Join(inputs, "review.diff"),
		WorkspaceDir: inputs,
		ScratchDir:   scratch,
		Timeout:      time.Minute,
	}
	if runtime.GOOS != "darwin" {
		t.Setenv("LETREVIEW_DISABLE_OS_SANDBOX", "1")
	}
	// Generous cancellation window: cold sandbox/sh startup can exceed
	// half a second before the descendant writes its first heartbeat.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := cfg.run(ctx, "PROMPT"); err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("cancellation took %s; process group was not killed", elapsed)
	}
	// The descendant must be dead: its heartbeat stops advancing. Watch
	// briefly and fail if it keeps beating after the group kill.
	st1, err := os.Stat(heartbeat)
	if err != nil {
		t.Fatalf("child never wrote a heartbeat: descendant did not start")
	}
	time.Sleep(400 * time.Millisecond)
	st2, err := os.Stat(heartbeat)
	if err == nil && st2.ModTime().After(st1.ModTime()) {
		t.Fatal("descendant kept running after cancellation; process group was not killed")
	}
}
