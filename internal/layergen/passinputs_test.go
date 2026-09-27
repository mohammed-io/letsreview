package layergen

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// inputCapture collects OnPassInputs callbacks behind a mutex.
type inputCapture struct {
	mu    sync.Mutex
	invoc map[PassName][]PassInvocation
}

func newInputCapture() *inputCapture {
	return &inputCapture{invoc: map[PassName][]PassInvocation{}}
}

func (c *inputCapture) hook(pass PassName, inv PassInvocation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invoc[pass] = append(c.invoc[pass], inv)
}

func (c *inputCapture) of(pass PassName) []PassInvocation {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.invoc[pass]
}

// inputFakes builds the canned per-pass fakes the other pipeline tests use.
func inputFakes() map[PassName]AgentRunner {
	return map[PassName]AgentRunner{
		PassLayers:   cannedRunner{cannedLayers},
		PassDescribe: cannedRunner{cannedDescribe},
		PassSecurity: cannedRunner{cannedSecurity},
		PassReview:   cannedRunner{cannedReview},
		PassDiagrams: cannedRunner{cannedDiagrams},
	}
}

// OnPassInputs must fire exactly once per pass's single-invocation run,
// with 1-based indices and the full rendered prompt intact (fakes are
// non-agy, so staged payloads ride inline and must appear verbatim in the
// captured prompt).
func TestOnPassInputsCapturesEveryInvocation(t *testing.T) {
	repo := gitRepoWithChanges(t)
	cap := newInputCapture()
	pipe := NewPipeline(Options{
		RepoPath:     repo,
		OutDir:       filepath.Join(t.TempDir(), "out"),
		Timeout:      30 * time.Second,
		Exec:         inputFakes(),
		OnPassInputs: cap.hook,
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	for _, pass := range []PassName{PassLayers, PassDescribe, PassSecurity, PassReview, PassDiagrams} {
		got := cap.of(pass)
		if len(got) != 1 {
			t.Fatalf("%s: captured %d invocations, want 1", pass, len(got))
		}
		if got[0].Invocation != 1 {
			t.Fatalf("%s: invocation index = %d, want 1", pass, got[0].Invocation)
		}
		if got[0].Prompt == "" {
			t.Fatalf("%s: captured an empty prompt", pass)
		}
		// renderPrompt substitutes the policy's per-invocation file-read
		// exceptions, so assert the policy header, not the raw template.
		if !strings.Contains(got[0].Prompt, "REVIEW SECURITY POLICY") {
			t.Fatalf("%s: prompt lost the shared security policy", pass)
		}
		// Test fakes are not RunnerConfig adapters: the command line stays
		// empty rather than guessing an invocation shape.
		if got[0].Bin != "" || len(got[0].Args) != 0 || got[0].Dir != "" {
			t.Fatalf("%s: fake invocation must not fabricate a command line, got bin=%q args=%v dir=%q", pass, got[0].Bin, got[0].Args, got[0].Dir)
		}
	}

	// The layers prompt embeds the file index payload inline; the capture
	// must show exactly what the model received.
	layers := cap.of(PassLayers)[0]
	if len(layers.Files) != 1 || layers.Files[0].Name != "layering-index.json" {
		t.Fatalf("layers files = %+v, want exactly layering-index.json", layers.Files)
	}
	if !strings.Contains(layers.Prompt, string(layers.Files[0].Content)) {
		t.Fatal("layers prompt must carry the staged payload content")
	}
	if !strings.Contains(layers.Prompt, string(fileIndexJSON(pipe.manifest.Files))) {
		t.Fatal("layers prompt lost the file index")
	}

	// Security and review carry diff + evidence (+ the legend), each
	// registered under their own pass — never cross-contaminated by the
	// parallel tier.
	sec := cap.of(PassSecurity)[0]
	secNames := map[string]bool{}
	for _, f := range sec.Files {
		secNames[f.Name] = true
	}
	for _, want := range []string{"security.diff", "security.evidence.md"} {
		if !secNames[want] {
			t.Fatalf("security inputs missing %s, got %v", want, secNames)
		}
	}
	rev := cap.of(PassReview)[0]
	revNames := map[string]bool{}
	for _, f := range rev.Files {
		revNames[f.Name] = true
	}
	for _, want := range []string{"review.diff", "review.evidence.md"} {
		if !revNames[want] {
			t.Fatalf("review inputs missing %s, got %v", want, revNames)
		}
	}
	if secNames["review.diff"] || revNames["security.diff"] {
		t.Fatal("staged payloads leaked across the parallel passes")
	}
}

// The staged-payload registry dedupes by slot name within one invocation,
// caps oversized content with a truncated flag, and resets with each
// snapshot so a pass's second invocation never sees the first one's files.
func TestPassInputsRegistryDedupeCapAndReset(t *testing.T) {
	p := NewPipeline(Options{})

	// Dedupe: registering the same slot twice keeps the latest content.
	p.notePromptPayload(PassLayers, "layering-index.json", []byte("stale"))
	p.notePromptPayload(PassLayers, "layering-index.json", []byte("fresh"))
	inv := p.captureInvocation(PassLayers, cannedRunner{out: "x"}, "PROMPT-1")
	if len(inv.Files) != 1 || inv.Files[0].Content != "fresh" {
		t.Fatalf("dedupe failed: %+v", inv.Files)
	}
	if inv.Invocation != 1 {
		t.Fatalf("first invocation index = %d, want 1", inv.Invocation)
	}

	// Per-invocation reset: nothing was staged since the capture.
	inv2 := p.captureInvocation(PassLayers, cannedRunner{out: "x"}, "PROMPT-2")
	if len(inv2.Files) != 0 {
		t.Fatalf("staged files leaked into the next invocation: %+v", inv2.Files)
	}
	if inv2.Invocation != 2 {
		t.Fatalf("second invocation index = %d, want 2", inv2.Invocation)
	}
	if inv2.Prompt != "PROMPT-2" {
		t.Fatalf("captured prompt = %q, want PROMPT-2", inv2.Prompt)
	}

	// Cap: oversized content truncates at maxInputFileBytes on a rune
	// boundary while Size keeps the full length.
	huge := strings.Repeat("x", maxInputFileBytes+10)
	p.notePromptPayload(PassSecurity, "security.diff", []byte(huge))
	inv3 := p.captureInvocation(PassSecurity, cannedRunner{out: "x"}, "PROMPT-3")
	if len(inv3.Files) != 1 {
		t.Fatalf("want 1 file, got %+v", inv3.Files)
	}
	f := inv3.Files[0]
	if !f.Truncated || len(f.Content) != maxInputFileBytes || f.Size != len(huge) {
		t.Fatalf("cap failed: truncated=%v len=%d size=%d", f.Truncated, len(f.Content), f.Size)
	}

	// Pass scoping: one pass's staged files never answer for another.
	p.notePromptPayload(PassReview, "review.diff", []byte("review-only"))
	invL := p.captureInvocation(PassLayers, cannedRunner{out: "x"}, "PROMPT-4")
	if len(invL.Files) != 0 {
		t.Fatalf("review payload leaked into layers: %+v", invL.Files)
	}
}

// A second-opinion invocation captures under its own pass name, with the
// corroboration prompt and its (empty) fake command line.
func TestOnPassInputsCapturesSecondOpinion(t *testing.T) {
	repo := gitRepoWithChanges(t)
	cap := newInputCapture()
	exec := inputFakes()
	exec[PassSecuritySecond] = cannedRunner{cannedSecurity}
	exec[PassReviewSecond] = cannedRunner{cannedReview}
	pipe := NewPipeline(Options{
		RepoPath:       repo,
		OutDir:         filepath.Join(t.TempDir(), "out"),
		Timeout:        30 * time.Second,
		Exec:           exec,
		OnPassInputs:   cap.hook,
		SecondOpinion:  SecondOpinionAlways,
		SecuritySecond: SecondOpinionConfig{Bin: "agy", Model: "test-model"},
		ReviewSecond:   SecondOpinionConfig{Bin: "agy", Model: "test-model"},
	})
	if _, err := pipe.Run(context.Background()); err != nil {
		t.Fatalf("run pipeline: %v", err)
	}
	for _, pass := range []PassName{PassSecuritySecond, PassReviewSecond} {
		got := cap.of(pass)
		if len(got) != 1 {
			t.Fatalf("%s: captured %d invocations, want 1", pass, len(got))
		}
		if got[0].Invocation != 1 {
			t.Fatalf("%s: invocation index = %d, want 1", pass, got[0].Invocation)
		}
		// The corroboration prompt renders the pass's template (placeholders
		// included); assert a distinctive marker per template instead of
		// byte-identity, which placeholder substitution would break.
		want := "Find actionable correctness and performance defects"
		if pass == PassSecuritySecond {
			want = "Review every change for security impact"
		}
		if !strings.Contains(got[0].Prompt, want) {
			t.Fatalf("%s prompt lost its template body", pass)
		}
	}
	// Primary invocations stay indexed under the primary pass names: the
	// corroboration did not shift their counters.
	if n := len(cap.of(PassSecurity)); n != 1 {
		t.Fatalf("security captured %d invocations, want 1", n)
	}
}

// For a concrete subprocess adapter the capture resolves the exact command
// line run() will launch: defaults applied, argv built for the prompt,
// cwd = the staged run directory.
func TestCaptureInvocationResolvesCommandLine(t *testing.T) {
	p := NewPipeline(Options{})
	runDir := t.TempDir()
	cfg := &RunnerConfig{
		Bin:          "agy",
		DiffPath:     filepath.Join(runDir, "inputs", "diff.patch"),
		WorkspaceDir: filepath.Join(runDir, "inputs"),
		ScratchDir:   filepath.Join(runDir, "scratch"),
	}
	inv := p.captureInvocation(PassLayers, cfg, "RENDERED PROMPT")
	if inv.Bin != "agy" {
		t.Fatalf("bin = %q, want agy", inv.Bin)
	}
	if inv.Dir != runDir {
		t.Fatalf("dir = %q, want %q", inv.Dir, runDir)
	}
	// argsFor returns the args WITHOUT the binary: execBounded receives
	// bin and args separately (matches os/exec argv semantics upstream).
	if len(inv.Args) < 2 || inv.Args[0] != "-p" {
		t.Fatalf("argv must lead with the prompt flag, got %v", inv.Args)
	}
	joined := strings.Join(inv.Args, " ")
	if !strings.Contains(joined, "RENDERED PROMPT") {
		t.Fatalf("argv lost the prompt: %v", inv.Args)
	}
	if !strings.Contains(joined, "--sandbox") {
		t.Fatalf("argv lost the review-only sandbox flag: %v", inv.Args)
	}
}

// Attach delivery (opencode): the capture records the staged prompt file
// — it is what the harness actually receives — and the recorded argv
// carries the -f path instead of the prompt bytes. Stdin delivery (codex)
// needs no file entry: the prompt bytes themselves are inv.Prompt.
func TestCaptureInvocationRecordsAttachedPromptFile(t *testing.T) {
	p := NewPipeline(Options{})
	runDir := t.TempDir()
	base := RunnerConfig{
		DiffPath:     filepath.Join(runDir, "inputs", "review.diff"),
		WorkspaceDir: filepath.Join(runDir, "inputs"),
		ScratchDir:   filepath.Join(runDir, "scratch"),
		Model:        "m",
	}
	opencode := base
	opencode.Bin = "opencode"
	opencode.pass = PassDescribe
	inv := p.captureInvocation(PassDescribe, &opencode, "RENDERED PROMPT")
	var file *PassInputFile
	for i := range inv.Files {
		if inv.Files[i].Name == "prompt-describe.txt" {
			file = &inv.Files[i]
		}
	}
	if file == nil {
		t.Fatalf("capture must record the staged prompt file, got %v", inv.Files)
	}
	if file.Content != "RENDERED PROMPT" || file.Size != len("RENDERED PROMPT") {
		t.Fatalf("captured prompt file = %+v", file)
	}
	joined := strings.Join(inv.Args, " ")
	if !strings.Contains(joined, "-f") || !strings.Contains(joined, filepath.Join(runDir, "inputs", "prompt-describe.txt")) {
		t.Fatalf("argv lost the staged prompt file: %v", inv.Args)
	}
	if strings.Contains(joined, "RENDERED PROMPT") {
		t.Fatalf("argv must stay prompt-free for attach delivery: %v", inv.Args)
	}

	codex := base
	codex.Bin = "codex"
	codex.pass = PassReview
	inv = p.captureInvocation(PassReview, &codex, "RENDERED PROMPT")
	if len(inv.Files) != 0 {
		t.Fatalf("stdin delivery must not record a prompt file, got %v", inv.Files)
	}
	if inv.Prompt != "RENDERED PROMPT" {
		t.Fatalf("stdin delivery must keep the prompt bytes on the invocation, got %q", inv.Prompt)
	}
}
