package layergen

import (
	"context"
	"fmt"
	"strings"
	"unicode"
)

func (p *Pipeline) layerBatches(st stagedRun) ([]layerJSONLBatch, error) {
	doc, err := loadStagedLayerContext(st)
	if err != nil {
		return nil, err
	}
	return buildLayerJSONLBatches(st.RawDiffText, doc, p.reviewCtx, maxLayerBatchBytes)
}

// layerPassPrompt stages every bounded JSONL part, then gives the harness a
// single prompt containing all references. Keeping parts separate preserves
// readable inputs and avoids a giant CLI argument for file-reference runners.
func (p *Pipeline) layerPassPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string, batches []layerJSONLBatch, useWAL bool) (string, error) {
	values := make([]string, 0, len(batches))
	for _, batch := range batches {
		name := layerInputName(pass, batch)
		ref, err := stagePromptPayload(st, name, batch.JSONL)
		if err != nil {
			return "", err
		}
		p.notePromptPayload(pass, name, batch.JSONL)
		value := string(batch.JSONL)
		if isAgyRunner(runner) {
			value = ref
		}
		values = append(values, value)
	}
	prompt := renderRunPrompt(runner, st, tmpl, map[string]string{"__LAYER_JSONL__": strings.Join(values, "\n")}, promptReadFiles(runner, values...)...)
	prompt = withFileRefNotice(runner, prompt)
	return withPromptContract(runner, pass, useWAL, prompt), nil
}

// layerInputName keeps the pass, stable layer ID, and readable layer title in
// the staged filename. The title is model-generated, so only ASCII letters
// and digits enter a plain filename; stageFile still enforces path safety.
func layerInputName(pass PassName, batch layerJSONLBatch) string {
	var slug strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(batch.Title) {
		if r > unicode.MaxASCII {
			continue
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			slug.WriteRune(r)
			lastDash = false
		} else if slug.Len() > 0 && !lastDash {
			slug.WriteByte('-')
			lastDash = true
		}
	}
	name := strings.Trim(slug.String(), "-")
	if len(name) > 64 {
		name = name[:64]
		if boundary := strings.LastIndexByte(name, '-'); boundary >= 24 {
			name = name[:boundary]
		}
	}
	if name == "" {
		name = "untitled"
	}
	return fmt.Sprintf("%s-%02d-%s-part-%02d.jsonl", pass, batch.LayerID, name, batch.Part)
}

// layerBatchPrompt stages one bounded JSONL part and renders the pass
// template with exactly that batch's records inline — the invocation unit
// for harnesses without file-reference reads, where joining every batch
// into one prompt exceeds provider request limits.
func (p *Pipeline) layerBatchPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string, batch layerJSONLBatch, useWAL bool) (string, error) {
	name := layerInputName(pass, batch)
	ref, err := stagePromptPayload(st, name, batch.JSONL)
	if err != nil {
		return "", err
	}
	p.notePromptPayload(pass, name, batch.JSONL)
	prompt := renderRunPrompt(runner, st, tmpl, map[string]string{"__LAYER_JSONL__": string(batch.JSONL)}, promptReadFiles(runner, ref)...)
	prompt = withFileRefNotice(runner, prompt)
	return withPromptContract(runner, pass, useWAL, prompt), nil
}

func (p *Pipeline) collectLayerCandidates(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl string, useWAL bool) ([]Candidate, int, error) {
	batches, err := p.layerBatches(st)
	if err != nil {
		return nil, 0, err
	}
	kind := strings.Split(string(pass), "-")[0]
	// File-reference runners (agy) read every staged batch from one small
	// prompt. Everyone else (attach/stdin delivery) would need every
	// layer's records inlined into a single request — on this diff that
	// rendered to 7MB and the provider rejected it outright — so they
	// review one bounded batch per invocation instead.
	if !isAgyRunner(runner) {
		return p.collectLayerCandidatesPerBatch(ctx, runner, st, pass, tmpl, kind, batches, useWAL)
	}
	prompt, err := p.layerPassPrompt(runner, st, pass, tmpl, batches, useWAL)
	if err != nil {
		return nil, 0, err
	}
	if _, err := runner.Run(ctx, prompt); err != nil {
		return nil, 0, err
	}
	// The WAL is the only source of truth for WAL-capable runners; a
	// non-WAL invocation on the agy path has nothing to decode (its
	// runner is always WAL-capable when useWAL is set).
	if useWAL {
		wal := readWAL(st)
		if !walHasPassRows(wal, pass) {
			return nil, 0, walMissingRowsError(runner, pass)
		}
		diag := func(msg string) { p.opts.progress(msg) }
		cands, err := FoldCandidates(wal, p.reg, kind, diag)
		if err != nil {
			return nil, 0, err
		}
		return cands, len(batchFiles(batches)), nil
	}
	return nil, 0, fmt.Errorf("%s: no output transport configured (neither WAL nor stdout)", pass)
}

// batchFiles unions every batch's file ids: the input coverage the agent
// received across the whole pass.
func batchFiles(batches []layerJSONLBatch) map[string]bool {
	files := map[string]bool{}
	for _, batch := range batches {
		for id := range batch.Files {
			files[id] = true
		}
	}
	return files
}

// collectLayerCandidatesPerBatch reviews one bounded batch per invocation.
// A batch that errors, produces no JSON, or fails validation is recorded
// as a progress diagnostic and skipped — partial successes stand, and the
// pass only fails when no batch answered at all. Candidates identical to
// an earlier batch's (same structured root-cause identity) collapse to
// the first.
//
// On WAL-capable runners (attach) every invocation appends to the shared
// result file and the fold runs once over the whole WAL afterwards; the
// WAL is the only source of truth there — an empty WAL is a pass failure,
// never a stdout parse.
func (p *Pipeline) collectLayerCandidatesPerBatch(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl, kind string, batches []layerJSONLBatch, useWAL bool) ([]Candidate, int, error) {
	out := make([]Candidate, 0, len(batches))
	seen := map[string]bool{}
	files := map[string]bool{}
	failures := 0
	for i, batch := range batches {
		if err := ctx.Err(); err != nil {
			return out, len(files), err
		}
		prompt, err := p.layerBatchPrompt(runner, st, pass, tmpl, batch, useWAL)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d staging failed: %v", pass, i+1, len(batches), err))
			continue
		}
		p.opts.progress(fmt.Sprintf("%s batch %d/%d (%s)", pass, i+1, len(batches), batch.Title))
		outBytes, err := runner.Run(ctx, prompt) // stdout is decode-only for non-WAL transports (fakes/codex)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d harness error: %v", pass, i+1, len(batches), err))
			continue
		}
		if useWAL && walCapable(runner) {
			continue
		}
		if next, ok := p.decodeBatchOutput(pass, kind, outBytes, batch, i, len(batches), seen, files); ok {
			out = append(out, next...)
		} else {
			failures++
		}
	}
	if useWAL && walCapable(runner) {
		// The WAL is the only source of truth for WAL-capable runners.
		wal := readWAL(st)
		if !walHasPassRows(wal, pass) {
			return nil, 0, walMissingRowsError(runner, pass)
		}
		diag := func(msg string) { p.opts.progress(msg) }
		cands, err := FoldCandidates(wal, p.reg, kind, diag)
		if err != nil {
			return nil, 0, err
		}
		return cands, len(batchFiles(batches)), nil
	}
	if len(out) == 0 && failures == len(batches) {
		return out, len(files), fmt.Errorf("%s: all %d batches failed", pass, len(batches))
	}
	return out, len(files), nil
}

// decodeBatchOutput decodes one batch invocation's stdout document into
// candidates, collapsing structured duplicates. Failures are progress
// diagnostics; ok reports whether the batch contributed.
func (p *Pipeline) decodeBatchOutput(pass PassName, kind, outBytes string, batch layerJSONLBatch, i, total int, seen map[string]bool, files map[string]bool) ([]Candidate, bool) {
	raw, err := extractJSON(outBytes)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s batch %d/%d produced no JSON: %v", pass, i+1, total, err))
		return nil, false
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s batch %d/%d invalid output: %v", pass, i+1, total, err))
		return nil, false
	}
	cands, err = ValidateCandidatesForPass(kind, cands, p.reg)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s batch %d/%d rejected: %v", pass, i+1, total, err))
		return nil, false
	}
	var kept []Candidate
	for _, c := range cands {
		id := identity(c)
		if seen[id] {
			continue
		}
		seen[id] = true
		kept = append(kept, c)
	}
	for id := range batch.Files {
		files[id] = true
	}
	return kept, true
}
