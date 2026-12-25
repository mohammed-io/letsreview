package layergen

import (
	"context"
	"os"
	"path/filepath"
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

// TestCodexPromptRidesStdoutTail: new codex ACP sessions receive the full prompt via session/prompt.
func TestCodexACPPromptGoesToSession(t *testing.T) {
	dir := t.TempDir()
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeACP(t, "codex-acp-stub", dir, []fakeACPCase{{Match: "FULL PROMPT", Answer: "CODEX-OK"}}, "", false)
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
	got, err := os.ReadFile(filepath.Join(dir, "calls.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), prompt) {
		t.Fatalf("session/prompt did not carry the full prompt: %q", got)
	}
}

// TestOpencodeACPPromptAndModel: opencode ACP receives the full prompt via
// session/prompt; a #variant model suffix is configured as model + effort.
func TestOpencodeACPPromptAndModel(t *testing.T) {
	dir := t.TempDir()
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := writeFakeACP(t, "opencode-stub", dir, []fakeACPCase{{Match: "FULL PROMPT", Answer: "OC-DONE"}}, "", false)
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
		t.Fatalf("out = %q, want OC-DONE", out)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "FULL PROMPT") {
		t.Fatalf("session/prompt did not carry the prompt")
	}
	config, err := os.ReadFile(filepath.Join(dir, "config.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), `"configId": "model"`) ||
		!strings.Contains(string(config), `"value": "prov/model"`) ||
		!strings.Contains(string(config), `"configId": "effort"`) ||
		!strings.Contains(string(config), `"value": "custom"`) {
		t.Fatalf("opencode config calls = %s", config)
	}
}
