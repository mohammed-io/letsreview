package layergen

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Bootstrap: file-based prompt delivery (QALAMIO-60).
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
// Non-agy harnesses keep today's inline delivery (generalized in
// QALAMIO-61).

// maxAgyInlinePromptBytes caps the final inline prompt for agy. Anything
// bigger risks silent relay truncation with the schema lost, so exceeding
// it fails the launch loudly instead of producing a wrong-shaped answer.
const maxAgyInlinePromptBytes = 32 << 10

// fileRefNotice explains file-based delivery without promising expansion.
const fileRefNotice = "\n\nRead the @-referenced payload files using file-reading tools, limited to the exact paths in the policy's file-read exceptions. You may also read the project Markdown snapshots listed in that policy. Do not run commands or read other files."

// isAgyRunner reports whether r is a live agy harness invocation, seeing
// through wrappers such as loggedRunner. Test fakes (any AgentRunner
// that is not a RunnerConfig underneath) never take the file-ref path,
// so existing prompt-content assertions keep passing.
func isAgyRunner(r AgentRunner) bool {
	var cfg RunnerConfig
	switch c := innerRunner(r).(type) {
	case RunnerConfig:
		cfg = c
	case *RunnerConfig:
		if c == nil {
			return false
		}
		cfg = *c
	default:
		return false
	}
	caps, err := harnessCaps(cfg.Bin)
	if err != nil {
		return false
	}
	return caps.Name == "agy"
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

// promptPayload returns the placeholder value for one bulky prompt slot:
// an @-reference to a freshly staged payload file for agy, or the raw
// content for every other harness (QALAMIO-61 puts those on files too).
// Either way the payload registers under the calling pass (QALAMIO-65) so
// the pass's next harness invocation captures it in the input inspector —
// an inlined payload never touches the filesystem, yet the model saw it.
func (p *Pipeline) promptPayload(pass PassName, r AgentRunner, st stagedRun, name string, content []byte) (string, error) {
	if !isAgyRunner(r) {
		p.notePromptPayload(pass, name, content)
		return string(content), nil
	}
	ref, err := stagePromptPayload(st, name, content)
	if err != nil {
		return "", err
	}
	p.notePromptPayload(pass, name, content)
	return ref, nil
}

// promptReadFiles receives only host-generated payload references from this
// invocation. Never discover permissions by scanning source or rendered text.
// Inline delivery grants no file reads, even if source contains @references.
func promptReadFiles(r AgentRunner, refs ...string) []string {
	if !isAgyRunner(r) {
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
// payloads ride @-references (agy only).
func withFileRefNotice(r AgentRunner, prompt string) string {
	if !isAgyRunner(r) {
		return prompt
	}
	return prompt + fileRefNotice
}
