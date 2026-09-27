package layergen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testStagedRun(t *testing.T) stagedRun {
	t.Helper()
	dir := t.TempDir()
	inputs := filepath.Join(dir, "inputs")
	if err := os.Mkdir(inputs, 0o700); err != nil {
		t.Fatal(err)
	}
	return stagedRun{Dir: dir, InputsDir: inputs, ScratchDir: filepath.Join(dir, "scratch")}
}

func TestIsAgyRunner(t *testing.T) {
	cases := []struct {
		name string
		r    AgentRunner
		want bool
	}{
		{"agy", RunnerConfig{Bin: "agy"}, true},
		{"agy path", RunnerConfig{Bin: "/usr/local/bin/agy"}, true},
		{"opencode", RunnerConfig{Bin: "opencode"}, false},
		{"codex", RunnerConfig{Bin: "codex"}, false},
		{"unknown bin", RunnerConfig{Bin: "bogus-harness"}, false},
		{"test fake", cannedRunner{out: "{}"}, false},
		{"logged agy", loggedRunner{name: PassLayers, inner: RunnerConfig{Bin: "agy"}}, true},
		{"logged fake", loggedRunner{name: PassLayers, inner: cannedRunner{out: "{}"}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isAgyRunner(tc.r); got != tc.want {
				t.Fatalf("isAgyRunner = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStagePromptPayload(t *testing.T) {
	st := testStagedRun(t)
	ref, err := stagePromptPayload(st, "describe-context.json", []byte(`[{"id":"file-1"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if ref != "@inputs/describe-context.json" {
		t.Fatalf("ref = %q, want %q", ref, "@inputs/describe-context.json")
	}
	raw, err := os.ReadFile(filepath.Join(st.InputsDir, "describe-context.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `[{"id":"file-1"}]` {
		t.Fatalf("staged content = %q", raw)
	}
	stt, err := os.Stat(filepath.Join(st.InputsDir, "describe-context.json"))
	if err != nil {
		t.Fatal(err)
	}
	if stt.Mode().Perm() != 0o600 {
		t.Fatalf("staged mode = %o, want 600", stt.Mode().Perm())
	}
	if _, err := stagePromptPayload(st, "../escape.json", []byte("x")); err == nil {
		t.Fatal("traversal name must fail")
	}
}

func TestPromptPayloadDelivery(t *testing.T) {
	t.Run("agy stages a file ref", func(t *testing.T) {
		st := testStagedRun(t)
		val, err := NewPipeline(Options{}).promptPayload(PassDescribe, RunnerConfig{Bin: "agy"}, st, "x.json", []byte("PAYLOAD"))
		if err != nil {
			t.Fatal(err)
		}
		if val != "@inputs/x.json" {
			t.Fatalf("val = %q, want @ref", val)
		}
		if _, err := os.Stat(filepath.Join(st.InputsDir, "x.json")); err != nil {
			t.Fatalf("payload file missing: %v", err)
		}
	})
	for _, bin := range []string{"opencode", "codex"} {
		t.Run(bin+" stays inline", func(t *testing.T) {
			st := testStagedRun(t)
			val, err := NewPipeline(Options{}).promptPayload(PassDescribe, RunnerConfig{Bin: bin}, st, "x.json", []byte("PAYLOAD"))
			if err != nil {
				t.Fatal(err)
			}
			if val != "PAYLOAD" {
				t.Fatalf("val = %q, want raw content", val)
			}
			if _, err := os.Stat(filepath.Join(st.InputsDir, "x.json")); !os.IsNotExist(err) {
				t.Fatal("no payload file must be staged for non-agy harnesses")
			}
		})
	}
}

func TestAgyInlinePromptCap(t *testing.T) {
	agy := RunnerConfig{Bin: "agy"}
	if _, err := agy.argsFor(strings.Repeat("x", maxAgyInlinePromptBytes)); err != nil {
		t.Fatalf("prompt at exactly the cap must pass: %v", err)
	}
	if _, err := agy.argsFor(strings.Repeat("x", maxAgyInlinePromptBytes+1)); err == nil {
		t.Fatal("prompt past the cap must fail loudly")
	} else if !strings.Contains(err.Error(), "stage bulky payloads") {
		t.Fatalf("cap error must point at file staging, got: %v", err)
	}
	// Other harnesses are unaffected by the agy relay cap.
	if _, err := (RunnerConfig{Bin: "opencode"}).argsFor(strings.Repeat("x", maxAgyInlinePromptBytes+1)); err != nil {
		t.Fatalf("opencode must not inherit the agy cap: %v", err)
	}
}

func TestDescribePromptRidesFileRefOnAgy(t *testing.T) {
	st := testStagedRun(t)
	runner := RunnerConfig{Bin: "agy"}
	ctx := `[{"id":"file-1","hunks":[[1,2,"+x"]]}]`
	val, err := NewPipeline(Options{}).promptPayload(PassDescribe, runner, st, "describe-context.json", []byte(ctx))
	if err != nil {
		t.Fatal(err)
	}
	prompt := withFileRefNotice(runner, renderPrompt(describePrompt, map[string]string{
		"__DESCRIBE_CONTEXT__": val,
	}, promptReadFiles(runner, val)...))
	if !strings.Contains(prompt, "@inputs/describe-context.json") {
		t.Fatal("rendered prompt must carry the @ref")
	}
	if strings.Contains(prompt, `"hunks"`) {
		t.Fatal("raw context must not ride inline on agy")
	}
	if !strings.Contains(prompt, "Read the @-referenced payload files") {
		t.Fatal("prompt must allow scoped payload file reads")
	}
	if len(prompt) > maxAgyInlinePromptBytes {
		t.Fatalf("inline prompt is %d bytes, over the %d cap", len(prompt), maxAgyInlinePromptBytes)
	}
	if _, err := runner.argsFor(prompt); err != nil {
		t.Fatalf("rendered agy prompt must clear the cap: %v", err)
	}
	// Non-agy rendering is byte-identical to the old inline behavior.
	plain := renderPrompt(describePrompt, map[string]string{"__DESCRIBE_CONTEXT__": ctx})
	if !strings.Contains(plain, `"hunks"`) || strings.Contains(plain, fileRefNotice) {
		t.Fatal("non-agy prompt must stay fully inline with no notice")
	}
}
