package layergen

import (
	"context"
	_ "embed"
	"errors"
	"fmt"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

//go:embed prompts/diagrams.txt
var diagramsPrompt string

// DiagramsPass draws grounded flows one bounded layer batch at a time.
type DiagramsPass struct{}

func (DiagramsPass) Name() PassName { return PassDiagrams }
func (DiagramsPass) Title() string  { return "Diagrams" }
func (DiagramsPass) Label() string  { return "diagrams" }

func (p *Pipeline) diagramBatch(ctx context.Context, runner AgentRunner, st stagedRun, batch layerJSONLBatch) ([]changestack.LayerDiagramsIn, error) {
	prompt, err := p.layerBatchPrompt(runner, st, PassDiagrams, diagramsPrompt, batch)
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
	return DecodeDiagrams(raw, map[int]bool{batch.LayerID: true})
}

func (DiagramsPass) Run(ctx context.Context, env passEnv) error {
	p, st := env.p, env.st
	runner := p.execFor(PassDiagrams, env.runners[PassDiagrams])
	p.startPass(PassDiagrams)
	batches, err := p.layerBatches(st)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return nil
	}
	byLayer := map[int]*changestack.LayerDiagramsIn{}
	completedFiles, failedFiles := map[string]bool{}, map[string]bool{}
	var order []int
	var failures []error
	for _, batch := range batches {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			break
		}
		entries, err := p.diagramBatch(ctx, runner, st, batch)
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
		for _, entry := range entries {
			dst := byLayer[entry.LayerID]
			if dst == nil {
				dst = &changestack.LayerDiagramsIn{LayerID: entry.LayerID}
				byLayer[entry.LayerID] = dst
				order = append(order, entry.LayerID)
			}
			for _, diagram := range entry.Diagrams {
				if len(dst.Diagrams) >= maxDiagramsPerLayer {
					break
				}
				duplicate := false
				for _, prior := range dst.Diagrams {
					if prior.Title == diagram.Title {
						duplicate = true
						break
					}
				}
				if !duplicate {
					dst.Diagrams = append(dst.Diagrams, diagram)
				}
			}
		}
	}
	result := make([]changestack.LayerDiagramsIn, 0, len(order))
	for _, id := range order {
		result = append(result, *byLayer[id])
	}
	p.mu.Lock()
	p.layerDiagrams = result
	p.mu.Unlock()
	if err := p.doMerge(); err != nil {
		failures = append(failures, fmt.Errorf("publish diagrams: %w", err))
	}
	covered := 0
	for id := range completedFiles {
		if !failedFiles[id] {
			covered++
		}
	}
	p.emitCoverage(PassDiagrams, covered, len(p.reviewCtx.Files)-covered)
	if len(failures) > 0 {
		p.failPassSoft(PassDiagrams, fmt.Errorf("diagram layer batches: %w", errors.Join(failures...)))
		return nil
	}
	p.finishPass(PassDiagrams)
	p.opts.progress(fmt.Sprintf("diagrams drawn for %d layers", len(result)))
	return nil
}
