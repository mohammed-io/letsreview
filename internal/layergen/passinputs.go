// Per-invocation input inspector (QALAMIO-65): every harness invocation's
// full inputs — the rendered prompt, the resolved command line, and the
// staged payload files — are captured at invocation START through
// Options.OnPassInputs, so the inputs are queryable while the pass still
// runs. Capture rides the same loggedRunner decoration as the pass logs:
// whatever tier produced the runner (primary, retry attempt, corroborating
// second opinion) reports through one hook.
//
// Payload staging (see bootstrap.go promptPayload) registers every payload
// it stages or inlines in a pass-scoped registry on the Pipeline; the
// invocation start snapshots and clears that pass's list. The registry is
// mutex-guarded because the parallel tier runs describe, security, review,
// and diagrams concurrently on one Pipeline.

package layergen

import "path/filepath"

// maxInputFileBytes caps one captured payload file's stored content. It
// mirrors the model-facing diff budget: payloads are bounded at staging
// time anyway, and the UI must not render unbounded blobs.
const maxInputFileBytes = 512 << 10

// PassInputFile is one staged (or inlined) prompt payload as captured for
// the inspector. Size is the payload's full byte length; Content holds at
// most maxInputFileBytes of it, with Truncated marking a cut.
type PassInputFile struct {
	Name      string `json:"name"`
	Size      int    `json:"size"`
	Truncated bool   `json:"truncated"`
	Content   string `json:"content"`
}

// PassInvocation is one harness invocation's full input set, fired at
// invocation start. Invocation is 1-based per pass per run (retry attempts
// continue the sequence). Bin/Args/Dir describe the subprocess the
// concrete adapter will launch; test fakes (any AgentRunner that is not a
// RunnerConfig underneath) carry them empty.
type PassInvocation struct {
	Invocation int
	Prompt     string
	Bin        string
	Args       []string
	Dir        string
	Files      []PassInputFile
}

// cappedPassInputFile builds one captured payload file entry, capping the
// stored content at maxInputFileBytes on a rune boundary.
func cappedPassInputFile(name string, content []byte) PassInputFile {
	captured := string(content)
	truncated := false
	if len(captured) > maxInputFileBytes {
		cut := captured[:maxInputFileBytes]
		// Back off a broken multi-byte rune at the cut.
		for len(cut) > 0 && !isRuneStart(cut[len(cut)-1]) {
			cut = cut[:len(cut)-1]
		}
		captured = cut
		truncated = true
	}
	return PassInputFile{Name: name, Size: len(content), Truncated: truncated, Content: captured}
}

// notePromptPayload registers one staged (or inlined) payload in the
// pass's registry so the next invocation of that pass captures it. The
// same slot name registered twice within one invocation keeps the latest
// content; content is capped at maxInputFileBytes with a truncated flag.
func (p *Pipeline) notePromptPayload(pass PassName, name string, content []byte) {
	entry := cappedPassInputFile(name, content)
	p.inputsMu.Lock()
	defer p.inputsMu.Unlock()
	files := p.stagedInputs[pass]
	for i := range files {
		if files[i].Name == name {
			files[i] = entry
			return
		}
	}
	p.stagedInputs[pass] = append(files, entry)
}

// isRuneStart reports whether b begins a UTF-8 rune (or is raw ASCII).
func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// captureInvocation assigns the invocation's index, snapshots the pass's
// staged payloads, and resolves the subprocess identity (bin, argv, dir)
// from the concrete adapter. The staged list resets with the snapshot, so
// the next invocation of the pass captures only payloads staged for it.
func (p *Pipeline) captureInvocation(pass PassName, inner AgentRunner, prompt string) PassInvocation {
	p.inputsMu.Lock()
	p.invocationSeq[pass]++
	inv := PassInvocation{
		Invocation: p.invocationSeq[pass],
		Prompt:     prompt,
		Files:      p.stagedInputs[pass],
	}
	delete(p.stagedInputs, pass)
	p.inputsMu.Unlock()
	if inv.Files == nil {
		inv.Files = []PassInputFile{}
	}
	if cfg, ok := innerRunner(inner).(*RunnerConfig); ok && cfg != nil {
		// The same values run() launches with: defaults applied, argv
		// built for this exact prompt, child cwd = staged run dir.
		c := cfg.withDefaults()
		inv.Bin = c.Bin
		if args, err := c.argsFor(prompt); err == nil {
			inv.Args = args
		}
		inv.Dir = filepath.Dir(c.WorkspaceDir)
		if caps, err := harnessCaps(c.Bin); err == nil && caps.PromptDelivery == PromptAttach {
			// Attach delivery (opencode): the staged prompt file is what
			// the harness actually received — capture it alongside the
			// payload files. Stdin delivery needs no entry: the prompt
			// bytes themselves are inv.Prompt.
			inv.Files = append(inv.Files, cappedPassInputFile(c.stagedPromptName(), []byte(prompt)))
		}
	}
	return inv
}

// firePassInputs publishes one captured invocation through
// Options.OnPassInputs. It never blocks the pass on a slow observer
// beyond the call itself — the same contract as OnPassLog.
func (p *Pipeline) firePassInputs(pass PassName, inv PassInvocation) {
	if hook := p.opts.OnPassInputs; hook != nil {
		hook(pass, inv)
	}
}
