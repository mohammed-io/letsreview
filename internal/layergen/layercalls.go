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
func (p *Pipeline) layerPassPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string, batches []layerJSONLBatch) (string, error) {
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
	return withFileRefNotice(runner, prompt), nil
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
func (p *Pipeline) layerBatchPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string, batch layerJSONLBatch) (string, error) {
	name := layerInputName(pass, batch)
	ref, err := stagePromptPayload(st, name, batch.JSONL)
	if err != nil {
		return "", err
	}
	p.notePromptPayload(pass, name, batch.JSONL)
	prompt := renderRunPrompt(runner, st, tmpl, map[string]string{"__LAYER_JSONL__": string(batch.JSONL)}, promptReadFiles(runner, ref)...)
	return withFileRefNotice(runner, prompt), nil
}

func (p *Pipeline) collectLayerCandidates(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl string) ([]Candidate, int, error) {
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
		return p.collectLayerCandidatesPerBatch(ctx, runner, st, pass, tmpl, kind, batches)
	}
	prompt, err := p.layerPassPrompt(runner, st, pass, tmpl, batches)
	if err != nil {
		return nil, 0, err
	}
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return nil, 0, err
	}
	raw, err := extractJSON(out)
	if err != nil {
		return nil, 0, err
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		return nil, 0, err
	}
	cands, err = ValidateCandidatesForPass(kind, cands, p.reg)
	if err != nil {
		return nil, 0, err
	}
	evidence, files := map[string]bool{}, map[string]bool{}
	for _, batch := range batches {
		for id := range batch.Files {
			files[id] = true
		}
		for id := range batch.Evidence {
			evidence[id] = true
		}
	}
	for _, candidate := range cands {
		if !evidence[candidate.PrimaryEvidence] {
			return nil, 0, fmt.Errorf("cited evidence not in supplied inputs: %s", candidate.PrimaryEvidence)
		}
		for _, id := range candidate.SupportingEvidence {
			if !evidence[id] {
				return nil, 0, fmt.Errorf("supporting evidence not in supplied inputs: %s", id)
			}
		}
	}
	return cands, len(files), nil
}

// collectLayerCandidatesPerBatch reviews one bounded batch per invocation.
// A batch that errors, produces no JSON, or fails validation is recorded
// as a progress diagnostic and skipped — partial successes stand, and the
// pass only fails when no batch answered at all. Candidates identical to
// an earlier batch's (same structured root-cause identity) collapse to
// the first.
func (p *Pipeline) collectLayerCandidatesPerBatch(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl, kind string, batches []layerJSONLBatch) ([]Candidate, int, error) {
	out := make([]Candidate, 0, len(batches))
	seen := map[string]bool{}
	files := map[string]bool{}
	failures := 0
	for i, batch := range batches {
		if err := ctx.Err(); err != nil {
			return out, len(files), err
		}
		prompt, err := p.layerBatchPrompt(runner, st, pass, tmpl, batch)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d staging failed: %v", pass, i+1, len(batches), err))
			continue
		}
		p.opts.progress(fmt.Sprintf("%s batch %d/%d (%s)", pass, i+1, len(batches), batch.Title))
		outBytes, err := runner.Run(ctx, prompt)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d harness error: %v", pass, i+1, len(batches), err))
			continue
		}
		raw, err := extractJSON(outBytes)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d produced no JSON: %v", pass, i+1, len(batches), err))
			continue
		}
		cands, err := DecodeCandidates(raw)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d invalid output: %v", pass, i+1, len(batches), err))
			continue
		}
		cands, err = ValidateCandidatesForPass(kind, cands, p.reg)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("%s batch %d/%d rejected: %v", pass, i+1, len(batches), err))
			continue
		}
		for _, c := range cands {
			id := identity(c)
			if seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, c)
		}
		for id := range batch.Files {
			files[id] = true
		}
	}
	if len(out) == 0 && failures == len(batches) {
		return out, len(files), fmt.Errorf("%s: all %d batches failed", pass, len(batches))
	}
	return out, len(files), nil
}
