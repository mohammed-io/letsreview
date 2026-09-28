package layergen

import (
	"context"
	"errors"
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

// layerBatchPrompt stages a real JSONL file for the input inspector and for
// file-reference harnesses. Direct-delivery harnesses receive its bytes
// inline, but the same named artifact remains inspectable.
func (p *Pipeline) layerBatchPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string, batch layerJSONLBatch) (string, error) {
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
	prompt := renderRunPrompt(runner, st, tmpl, map[string]string{"__LAYER_JSONL__": value}, promptReadFiles(runner, value)...)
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

func (p *Pipeline) candidateBatch(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl string, batch layerJSONLBatch) ([]Candidate, error) {
	prompt, err := p.layerBatchPrompt(runner, st, pass, tmpl, batch)
	if err != nil {
		return nil, err
	}
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return nil, err
	}
	raw, err := extractJSON(out)
	if err != nil {
		return nil, err
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		return nil, err
	}
	kind := strings.Split(string(pass), "-")[0]
	cands, err = ValidateCandidatesForPass(kind, cands, p.reg)
	if err != nil {
		return nil, err
	}
	for _, candidate := range cands {
		if !batch.Evidence[candidate.PrimaryEvidence] {
			return nil, fmt.Errorf("cited evidence not in this input: %s", candidate.PrimaryEvidence)
		}
		for _, id := range candidate.SupportingEvidence {
			if !batch.Evidence[id] {
				return nil, fmt.Errorf("supporting evidence not in this input: %s", id)
			}
		}
	}
	return cands, nil
}

func (p *Pipeline) collectLayerCandidates(ctx context.Context, runner AgentRunner, st stagedRun, pass PassName, tmpl string) ([]Candidate, int, error) {
	batches, err := p.layerBatches(st)
	if err != nil {
		return nil, 0, err
	}
	seen := map[string]bool{}
	completedFiles := map[string]bool{}
	failedFiles := map[string]bool{}
	var all []Candidate
	var failures []error
	for _, batch := range batches {
		if err := ctx.Err(); err != nil {
			return all, 0, err
		}
		cands, err := p.candidateBatch(ctx, runner, st, pass, tmpl, batch)
		if err != nil {
			failures = append(failures, fmt.Errorf("layer %d part %d: %w", batch.LayerID, batch.Part, err))
			for id := range batch.Files {
				failedFiles[id] = true
			}
			continue
		}
		for id := range batch.Files {
			completedFiles[id] = true
		}
		for _, candidate := range cands {
			id := identity(candidate)
			if seen[id] {
				continue
			}
			seen[id] = true
			all = append(all, candidate)
		}
	}
	covered := 0
	for id := range completedFiles {
		if !failedFiles[id] {
			covered++
		}
	}
	return all, covered, errors.Join(failures...)
}
