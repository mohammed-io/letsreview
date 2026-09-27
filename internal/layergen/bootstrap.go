package layergen

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Bootstrap: per-harness prompt delivery (QALAMIO-60, QALAMIO-61).
//
// Large review passes silently degraded because the full prompt (template +
// diff context) rode inline as a CLI argument: measured Sep 2026, agy
// relays only ~192KB of -p to the model, dropping the output schema that
// sits after the context. The model then improvises a wrong-shaped answer
// (or returns empty when only elision markers survive the relay).
//
// agy @file references require the agent to read the named files; they
// are not guaranteed to expand inline. Every harness starts inside the staged run
// directory, so bootstrap stages each bulky payload (the diff, evidence
// tables, describe context, file index) as a 0600 file under inputs/ and
// substitutes an @inputs/<name> reference where the content used to ride
// inline. Instructions and the output schema stay inline; only bulk moves.
//
// The other harnesses receive the whole rendered prompt directly, so their
// payload slots ride inline inside it: codex pipes the prompt to stdin
// (exec appends it as a <stdin> block) and opencode reads it from one
// staged file attached via run -f. The transport is per harness
// (HarnessCaps.PromptDelivery); the slot decision below is the one place
// that branches on it.

// maxAgyInlinePromptBytes caps the final inline prompt for argv delivery
// (inline/fileRef). Anything bigger risks silent relay truncation with the
// schema lost, so exceeding it fails the launch loudly instead of
// producing a wrong-shaped answer.
const maxAgyInlinePromptBytes = 32 << 10

// maxStdinPromptBytes bounds the stdin delivery (codex). A pipe has no
// ARG_MAX, so this is a runaway guard — 32x the argv budget — not a relay
// limit; payloads are bounded at staging time anyway.
const maxStdinPromptBytes = 32 * maxAgyInlinePromptBytes

// maxInlineSlotBytes bounds one payload slot that may ride inline in the
// rendered prompt regardless of delivery mode: on fileRef harnesses (agy)
// slots past it stage as @-referenced files, on direct-delivery harnesses
// (codex, opencode) every slot rides the prompt anyway. The value leaves
// generous headroom under maxAgyInlinePromptBytes for the policy,
// instructions, and output schema (the largest frame is ~7KB), so an
// inlined slot can never push a fileRef prompt past the final budget —
// and small payloads (the layering index) skip staging and the model's
// file-read round trip entirely.
const maxInlineSlotBytes = 16 << 10

// fileRefNotice explains file-based delivery without promising expansion.
const fileRefNotice = "\n\nRead the @-referenced payload files using file-reading tools, limited to the exact paths in the policy's file-read exceptions. You may also read the project Markdown snapshots listed in that policy. Do not run commands or read other files."

// runnerCaps resolves the harness capabilities behind r, seeing through
// wrappers such as loggedRunner. ok is false for test fakes (any
// AgentRunner that is not a RunnerConfig underneath) and unknown binaries;
// those never take a harness-specific delivery path.
func runnerCaps(r AgentRunner) (caps HarnessCaps, ok bool) {
	var cfg RunnerConfig
	switch c := innerRunner(r).(type) {
	case RunnerConfig:
		cfg = c
	case *RunnerConfig:
		if c == nil {
			return HarnessCaps{}, false
		}
		cfg = *c
	default:
		return HarnessCaps{}, false
	}
	caps, err := harnessCaps(cfg.Bin)
	if err != nil {
		return HarnessCaps{}, false
	}
	return caps, true
}

// isAgyRunner reports whether r is a live agy harness invocation (fileRef
// delivery). Test fakes never take the file-ref path, so existing
// prompt-content assertions keep passing.
func isAgyRunner(r AgentRunner) bool {
	caps, ok := runnerCaps(r)
	return ok && caps.PromptDelivery == PromptFileRef
}

// innerRunner unwraps runners that decorate another runner (loggedRunner
// records pass logs around the resolved adapter) so harness detection
// always sees the concrete adapter that will execute.
func innerRunner(r AgentRunner) AgentRunner {
	for {
		u, ok := r.(interface{ unwrap() AgentRunner })
		if !ok {
			return r
		}
		r = u.unwrap()
	}
}

// stagePromptPayload writes content as a staged input and returns the
// @-reference the agent reads, relative to the run directory the harness
// starts in (e.g. "@inputs/describe-context.json"). Names go through the
// same traversal and permission checks as every other staged file.
func stagePromptPayload(st stagedRun, name string, content []byte) (string, error) {
	path, err := stageFile(st.InputsDir, name, content)
	if err != nil {
		return "", fmt.Errorf("stage prompt payload %s: %w", name, err)
	}
	rel, err := filepath.Rel(st.Dir, path)
	if err != nil {
		return "", fmt.Errorf("prompt payload %s outside run dir: %w", name, err)
	}
	return "@" + filepath.ToSlash(rel), nil
}

// promptPayload returns the placeholder value for one bulky prompt slot —
// the single place that branches on delivery (QALAMIO-61):
//
//   - fileRef harnesses (agy) stage slots past maxInlineSlotBytes as 0600
//     files and get an @inputs/<name> reference back; smaller slots ride
//     inline because staging (and the model's file-read round trip) buys
//     nothing for a small payload;
//   - stdin (codex) and attach (opencode) harnesses receive the whole
//     rendered prompt directly, so every slot rides inline inside it.
//
// Either way the payload registers under the calling pass (QALAMIO-65) so
// the pass's next harness invocation captures it in the input inspector —
// an inlined payload never touches the filesystem, yet the model saw it.
func (p *Pipeline) promptPayload(pass PassName, r AgentRunner, st stagedRun, name string, content []byte) (string, error) {
	if caps, ok := runnerCaps(r); ok && caps.PromptDelivery == PromptFileRef && len(content) > maxInlineSlotBytes {
		ref, err := stagePromptPayload(st, name, content)
		if err != nil {
			return "", err
		}
		p.notePromptPayload(pass, name, content)
		return ref, nil
	}
	p.notePromptPayload(pass, name, content)
	return string(content), nil
}

// promptReadFiles receives only host-generated payload references from this
// invocation. Never discover permissions by scanning source or rendered text.
// Direct delivery (stdin, attach) grants no file reads, even if source
// contains @references: the harness received the bytes themselves.
func promptReadFiles(r AgentRunner, refs ...string) []string {
	caps, ok := runnerCaps(r)
	if !ok || caps.PromptDelivery != PromptFileRef {
		return nil
	}
	var files []string
	for _, ref := range refs {
		if strings.HasPrefix(ref, "@inputs/") {
			files = append(files, strings.TrimPrefix(ref, "@"))
		}
	}
	return files
}

// withFileRefNotice appends the file-read notice when the prompt's
// payloads ride @-references (fileRef delivery, agy). Stdin and attach
// deliveries receive the content directly, so they need no notice — and
// none may claim otherwise.
func withFileRefNotice(r AgentRunner, prompt string) string {
	caps, ok := runnerCaps(r)
	if !ok || caps.PromptDelivery != PromptFileRef {
		return prompt
	}
	return prompt + fileRefNotice
}
