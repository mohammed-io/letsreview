package layergen

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

//go:embed prompts/diagrams.txt
var diagramsPrompt string

// DiagramsPass draws grounded flows from all staged layer parts in one call.
type DiagramsPass struct{}

func (DiagramsPass) Name() PassName { return PassDiagrams }
func (DiagramsPass) Title() string  { return "Diagrams" }
func (DiagramsPass) Label() string  { return "diagrams" }

func (DiagramsPass) Run(ctx context.Context, env passEnv) error {
	p, st := env.p, env.st
	runner := p.execFor(PassDiagrams, env.runners[PassDiagrams])
	p.startPass(PassDiagrams)
	covered := 0
	defer func() { p.emitCoverage(PassDiagrams, covered, len(p.reviewCtx.Files)-covered) }()
	batches, err := p.layerBatches(st)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return nil
	}
	prompt, err := p.layerPassPrompt(runner, st, PassDiagrams, diagramsPrompt, batches)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return nil
	}
	var drawn []changestack.LayerDiagramsIn
	files := map[string]bool{}
	if isAgyRunner(runner) {
		out, err := runner.Run(ctx, prompt)
		if err != nil {
			p.failPassSoft(PassDiagrams, err)
			return nil
		}
		raw, err := extractJSON(out)
		if err != nil {
			p.failPassSoft(PassDiagrams, err)
			return nil
		}
		layers := map[int]bool{}
		for _, batch := range batches {
			layers[batch.LayerID] = true
			for id := range batch.Files {
				files[id] = true
			}
		}
		result, err := DecodeDiagrams(raw, layers)
		if err != nil {
			p.failPassSoft(PassDiagrams, err)
			return nil
		}
		drawn = result
		covered = len(files)
	} else {
		// Attach/stdin runners inline their records: one bounded batch per
		// invocation, diagrams merged per layer. A failing batch is a
		// diagnostic; the pass fails only when nothing was drawn at all.
		byLayer := map[int]*changestack.LayerDiagramsIn{}
		failures := 0
		for i, batch := range batches {
			if err := ctx.Err(); err != nil {
				break
			}
			prompt, err := p.layerBatchPrompt(runner, st, PassDiagrams, diagramsPrompt, batch)
			if err != nil {
				failures++
				p.opts.progress(fmt.Sprintf("diagrams batch %d/%d staging failed: %v", i+1, len(batches), err))
				continue
			}
			p.opts.progress(fmt.Sprintf("diagrams batch %d/%d (%s)", i+1, len(batches), batch.Title))
			out, err := runner.Run(ctx, prompt)
			if err != nil {
				failures++
				p.opts.progress(fmt.Sprintf("diagrams batch %d/%d harness error: %v", i+1, len(batches), err))
				continue
			}
			raw, err := extractJSON(out)
			if err != nil {
				failures++
				p.opts.progress(fmt.Sprintf("diagrams batch %d/%d produced no JSON: %v", i+1, len(batches), err))
				continue
			}
			result, err := DecodeDiagrams(raw, map[int]bool{batch.LayerID: true})
			if err != nil {
				failures++
				p.opts.progress(fmt.Sprintf("diagrams batch %d/%d invalid output: %v", i+1, len(batches), err))
				continue
			}
			for _, ld := range result {
				if existing, ok := byLayer[ld.LayerID]; ok {
					existing.Diagrams = append(existing.Diagrams, ld.Diagrams...)
					continue
				}
				byLayer[ld.LayerID] = &changestack.LayerDiagramsIn{LayerID: ld.LayerID, Diagrams: ld.Diagrams}
			}
			for id := range batch.Files {
				files[id] = true
			}
		}
		for _, ld := range byLayer {
			drawn = append(drawn, *ld)
		}
		covered = len(files)
		if len(drawn) == 0 && failures == len(batches) {
			p.failPassSoft(PassDiagrams, fmt.Errorf("diagrams: all %d batches failed", len(batches)))
			return nil
		}
	}
	layers := map[int]bool{}
	for _, batch := range batches {
		layers[batch.LayerID] = true
	}
	p.mu.Lock()
	p.layerDiagrams = drawn
	p.mu.Unlock()
	if err := p.doMerge(); err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("publish diagrams: %w", err))
		return nil
	}
	p.finishPass(PassDiagrams)
	p.opts.progress(fmt.Sprintf("diagrams drawn for %d layers", len(drawn)))
	return nil
}
