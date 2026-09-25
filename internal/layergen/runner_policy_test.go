package layergen

// Review-only execution policy tests. These cover the enforced argv and
// staging boundaries — what invocation shape a non-cooperating harness gets
// when launched through RunnerConfig — not the harness model itself.

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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
		{"", SecondOpinionOff, false},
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
	for _, bin := range []string{"pi", "/usr/local/bin/pi", "my-custom-agent", ""} {
		if _, err := harnessCaps(bin); err == nil {
			t.Fatalf("harnessCaps(%q) should fail closed", bin)
		}
	}
	agy, err := harnessCaps("agy")
	if err != nil {
		t.Fatal(err)
	}
	if !agy.ReadOnlySandbox || !agy.StructuredOutput || !agy.SupportsReasoning("high") {
		t.Fatalf("agy capabilities wrong: %+v", agy)
	}
	oc, err := harnessCaps("opencode")
	if err != nil {
		t.Fatal(err)
	}
	// No sandbox facility; effort rides #variants (verified live: #low
	// and #minimal accepted, garbage variants rejected with no-route).
	if oc.ReadOnlySandbox || !oc.StructuredOutput || !oc.SupportsReasoning("low") || !oc.SupportsReasoning("minimal") {
		t.Fatalf("opencode capabilities wrong: %+v", oc)
	}
	codex, err := harnessCaps("codex")
	if err != nil {
		t.Fatal(err)
	}
	if !codex.ReadOnlySandbox || !codex.SupportsReasoning("low") {
		t.Fatalf("codex capabilities wrong: %+v", codex)
	}
	if codex.SupportsReasoning("turbo") {
		t.Fatalf("codex must reject unknown reasoning: %+v", codex)
	}
}

func TestCodexArgvCarriesReasoningEffort(t *testing.T) {
	cfg := RunnerConfig{Bin: "codex", Model: "m", Reasoning: "low", WorkspaceDir: "/tmp/x"}
	args, err := cfg.argsFor("PROMPT")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for i, a := range args {
		if a == "-c" && i+1 < len(args) && args[i+1] == "model_reasoning_effort=low" {
			found = true
		}
	}
	if !found {
		t.Fatalf("codex low reasoning must set model_reasoning_effort: %v", args)
	}
	plain, err := RunnerConfig{Bin: "codex", Model: "m", WorkspaceDir: "/tmp/x"}.argsFor("PROMPT")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range plain {
		if a == "model_reasoning_effort=low" {
			t.Fatalf("default codex argv must not set effort: %v", plain)
		}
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

// A bare binary name must resolve through PATH, never the server's working
// directory: starting the server from inside the reviewed repo must not
// falsely trip the check (regression: filepath.Abs("agy") used CWD).
func TestRejectRepoRelativeBinBareNameUsesPATH(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	bin := filepath.Join(outside, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", outside+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := rejectRepoRelativeBin("agy", repo); err != nil {
		t.Fatalf("PATH-resolved binary outside the repo rejected: %v", err)
	}

	// Same bare name, but PATH resolves it inside the repo: still refused.
	repoBinDir := filepath.Join(repo, "tools")
	if err := os.MkdirAll(repoBinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoBinDir, "agy"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", repoBinDir)
	if err := rejectRepoRelativeBin("agy", repo); err == nil {
		t.Fatal("bare name resolving inside the repo must be rejected")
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

// fakeAgy writes an "agent" script whose name carries agy so the
// capability gate accepts it.
func fakeAgy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-agy")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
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
	// Generous cancellation window: cold sh startup can exceed half a
	// second before the descendant writes its first heartbeat.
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

func TestUnwrapOpencodeJSONL(t *testing.T) {
	fenced := "```json\n{\"layers\":[]}\n```"
	stream := "{\"type\":\"step_start\",\"sessionID\":\"ses_x\"}\n" +
		"{\"type\":\"text\",\"sessionID\":\"ses_x\",\"part\":{\"id\":\"p1\",\"type\":\"text\",\"text\":" + strconv.Quote(fenced) + "}}\n" +
		"{\"type\":\"finish\",\"sessionID\":\"ses_x\"}\n"
	got := unwrapOpencodeJSONL(stream)
	if !strings.Contains(got, "{\"layers\":[]}") {
		t.Fatalf("answer text not extracted: %q", got)
	}
	if strings.Contains(got, "step_start") {
		t.Fatalf("envelope leaked into output: %q", got)
	}
	// No text events: raw output passes through for honest errors.
	raw := "plain failure, no json here"
	if got := unwrapOpencodeJSONL(raw); got != raw {
		t.Fatalf("non-envelope output must pass through: %q", got)
	}
}

func TestOpencodeArgvKeepsExplicitVariant(t *testing.T) {
	cfg := RunnerConfig{Bin: "opencode", Model: "prov/model#custom", Reasoning: "low", WorkspaceDir: "/tmp/x"}
	args, err := cfg.argsFor("PROMPT")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "prov/model#custom") {
		t.Fatalf("explicit variant must survive: %v", args)
	}
	if strings.Contains(joined, "#low") {
		t.Fatalf("must not double-append variant: %v", args)
	}
}
