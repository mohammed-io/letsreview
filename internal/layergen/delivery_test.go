package layergen

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Per-harness prompt delivery (QALAMIO-61): every supported harness maps
// to exactly one delivery mode, and the argv/stdin/staged-file shape of a
// real launch matches that mode. The stub harnesses below are shell
// scripts outside the repository, mirroring how the pass-log tests fake a
// harness binary.

func TestPromptDeliveryCapabilityTable(t *testing.T) {
	cases := []struct {
		bin  string
		want PromptDelivery
	}{
		{"agy", PromptFileRef},
		{"/usr/local/bin/agy", PromptFileRef},
		{"codex", PromptStdin},
		{"/opt/homebrew/bin/codex", PromptStdin},
		{"opencode", PromptAttach},
		{"/Users/x/.opencode/bin/opencode", PromptAttach},
	}
	for _, tc := range cases {
		caps, err := harnessCaps(tc.bin)
		if err != nil {
			t.Fatalf("harnessCaps(%q): %v", tc.bin, err)
		}
		if caps.PromptDelivery != tc.want {
			t.Fatalf("harnessCaps(%q).PromptDelivery = %q, want %q", tc.bin, caps.PromptDelivery, tc.want)
		}
	}
	// Unsupported harnesses fail closed: no delivery mode at all.
	for _, bin := range []string{"pi", "my-custom-agent", ""} {
		if _, err := harnessCaps(bin); err == nil {
			t.Fatalf("harnessCaps(%q) must fail closed", bin)
		}
	}
}

func TestDirectDeliveryAddsNoFileRefNotice(t *testing.T) {
	for _, bin := range []string{"codex", "opencode"} {
		var r AgentRunner = RunnerConfig{Bin: bin}
		prompt := withFileRefNotice(r, "BODY")
		if prompt != "BODY" {
			t.Fatalf("%s: direct delivery must not append the @ref notice: %q", bin, prompt)
		}
		if files := promptReadFiles(r, "@inputs/x.json"); files != nil {
			t.Fatalf("%s: direct delivery must not grant payload file reads: %v", bin, files)
		}
	}
}

// TestCodexPromptRidesStdin: the full prompt reaches the child's stdin and
// never the command line (codex exec appends stdin as a <stdin> block).
func TestCodexPromptRidesStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake harness")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex-stub")
	script := "#!/bin/sh\ncat > \"$STDIN_OUT\"\nprintf '%s' \"$*\" > \"$ARGV_OUT\"\necho 'CODEX-OK'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	stdinOut := filepath.Join(dir, "stdin.txt")
	argvOut := filepath.Join(dir, "argv.txt")
	t.Setenv("STDIN_OUT", stdinOut)
	t.Setenv("ARGV_OUT", argvOut)
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := RunnerConfig{
		Bin:          bin,
		Model:        "m",
		DiffPath:     filepath.Join(inputs, "review.diff"),
		WorkspaceDir: inputs,
		Timeout:      10,
	}.withDefaults()
	prompt := "FULL PROMPT WITH THE STAGED CONTEXT INLINE"
	out, err := cfg.run(context.Background(), prompt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "CODEX-OK" {
		t.Fatalf("out = %q, want CODEX-OK", out)
	}
	got, err := os.ReadFile(stdinOut)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != prompt {
		t.Fatalf("stdin = %q, want the full prompt", got)
	}
	argv, err := os.ReadFile(argvOut)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argv), "FULL PROMPT") {
		t.Fatalf("argv must stay prompt-free, got %q", argv)
	}
	for _, want := range []string{"exec", "-s", "read-only", "--ephemeral", "--skip-git-repo-check", "-C", inputs, "-m", "m"} {
		if !strings.Contains(string(argv), want) {
			t.Fatalf("codex argv missing %q: %q", want, argv)
		}
	}
}

// TestOpencodePromptRidesAttachedFile: the full prompt stages as one 0600
// file under the inputs directory; argv is `run -m <model> --format json
// -f <staged> "<tiny pointer>"`, so its size never depends on the prompt.
func TestOpencodePromptRidesAttachedFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script fake harness")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode-stub")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$ARGV_OUT\"\nprev=\"\"\nfor a in \"$@\"; do\n  if [ \"$prev\" = \"-f\" ]; then cat \"$a\" > \"$ATTACH_OUT\"; fi\n  prev=\"$a\"\ndone\nprintf '%s\\n' '{\"type\":\"text\",\"part\":{\"text\":\"OC-DONE\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	argvOut := filepath.Join(dir, "argv.txt")
	attachOut := filepath.Join(dir, "attach.txt")
	t.Setenv("ARGV_OUT", argvOut)
	t.Setenv("ATTACH_OUT", attachOut)
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := RunnerConfig{
		Bin:          bin,
		Model:        "prov/model#custom",
		DiffPath:     filepath.Join(inputs, "review.diff"),
		WorkspaceDir: inputs,
		Timeout:      10,
		pass:         PassDescribe,
	}.withDefaults()
	prompt := strings.Repeat("FULL PROMPT ", 4000)
	out, err := cfg.run(context.Background(), prompt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "OC-DONE" {
		t.Fatalf("out = %q, want the unwrapped answer", out)
	}
	stagedPath := filepath.Join(inputs, cfg.stagedPromptName())
	argv, err := os.ReadFile(argvOut)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	want := []string{"run", "-m", "prov/model#custom", "--format", "json", "-f", stagedPath, attachPromptPointer}
	if len(lines) != 1 || lines[0] != strings.Join(want, " ") {
		t.Fatalf("opencode argv = %q, want %q", lines, want)
	}
	// The pointer keeps the command line independent of prompt size.
	if len(attachPromptPointer) > 80 {
		t.Fatalf("attach pointer grew: %d bytes", len(attachPromptPointer))
	}
	attached, err := os.ReadFile(attachOut)
	if err != nil {
		t.Fatal(err)
	}
	if string(attached) != prompt {
		t.Fatalf("attached file lost the prompt (%d vs %d bytes)", len(attached), len(prompt))
	}
	info, err := os.Stat(stagedPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("staged prompt mode = %o, want 600", info.Mode().Perm())
	}
	if cfg.stagedPromptName() != "prompt-describe.txt" {
		t.Fatalf("staged prompt name = %q, want the pass-scoped name", cfg.stagedPromptName())
	}
}
