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
	prompt, err := p.layerPassPrompt(runner, st, PassDiagrams, diagramsPrompt, batches, true)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return nil
	}
	layers := map[int]bool{}
	for _, batch := range batches {
		layers[batch.LayerID] = true
	}
	var drawn []changestack.LayerDiagramsIn
	files := map[string]bool{}
	if isAgyRunner(runner) {
		if _, err := runner.Run(ctx, prompt); err != nil {
			p.failPassSoft(PassDiagrams, err)
			return nil
		}
		// The WAL is the only source of truth for WAL-capable runners.
		wal := readWAL(st)
		if !walHasPassRows(wal, PassDiagrams) {
			p.failPassSoft(PassDiagrams, walMissingRowsError(runner, PassDiagrams))
			return nil
		}
		diag := func(msg string) { p.opts.progress(msg) }
		drawn, err = FoldDiagrams(wal, layers, diag)
		if err != nil {
			p.failPassSoft(PassDiagrams, err)
			return nil
		}
		covered = len(batchFiles(batches))
	} else if walCapable(runner) {
		// Attach runners inline their records: one bounded batch per
		// invocation appending to the shared WAL, folded once at the end.
		// The WAL is the only source of truth: an empty WAL soft-fails.
		if !p.diagramsWALBatches(ctx, runner, st, batches, layers, files, &drawn, &covered) {
			return nil
		}
	} else {
		// Stdin runners and fakes inline their records: one bounded batch
		// per invocation, diagrams merged per layer. A failing batch is a
		// diagnostic; the pass fails only when nothing was drawn at all.
		byLayer := map[int]*changestack.LayerDiagramsIn{}
		failures := 0
		for i, batch := range batches {
			if err := ctx.Err(); err != nil {
				break
			}
			prompt, err := p.layerBatchPrompt(runner, st, PassDiagrams, diagramsPrompt, batch, false)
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
			if !p.accumulateDiagramsBatch(out, batch, map[int]bool{batch.LayerID: true}, i, len(batches), byLayer, files) {
				failures++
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

// diagramsWALBatches runs one bounded batch invocation per layer part on
// WAL-capable non-agy runners (attach): every invocation appends to the
// shared result file, and the fold runs once over the whole WAL
// afterwards. The WAL is the only source of truth: an empty WAL soft-fails.
// ok is false only when the pass already recorded its soft failure.
func (p *Pipeline) diagramsWALBatches(ctx context.Context, runner AgentRunner, st stagedRun, batches []layerJSONLBatch, layers map[int]bool, files map[string]bool, drawn *[]changestack.LayerDiagramsIn, covered *int) (ok bool) {
	failures := 0
	for i, batch := range batches {
		if err := ctx.Err(); err != nil {
			break
		}
		prompt, err := p.layerBatchPrompt(runner, st, PassDiagrams, diagramsPrompt, batch, true)
		if err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("diagrams batch %d/%d staging failed: %v", i+1, len(batches), err))
			continue
		}
		p.opts.progress(fmt.Sprintf("diagrams batch %d/%d (%s)", i+1, len(batches), batch.Title))
		if _, err := runner.Run(ctx, prompt); err != nil {
			failures++
			p.opts.progress(fmt.Sprintf("diagrams batch %d/%d harness error: %v", i+1, len(batches), err))
			continue
		}
	}
	wal := readWAL(st)
	if !walHasPassRows(wal, PassDiagrams) {
		if failures > 0 {
			p.failPassSoft(PassDiagrams, fmt.Errorf("diagrams: all %d batches failed", failures))
			return false
		}
		p.failPassSoft(PassDiagrams, walMissingRowsError(runner, PassDiagrams))
		return false
	}
	diag := func(msg string) { p.opts.progress(msg) }
	folded, err := FoldDiagrams(wal, layers, diag)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return false
	}
	*drawn = folded
	*covered = len(batchFiles(batches))
	return true
}

// accumulateDiagramsBatch decodes one batch invocation's stdout document
// and merges its layers into byLayer. Failures are progress diagnostics;
// ok reports whether the batch contributed.
func (p *Pipeline) accumulateDiagramsBatch(out string, batch layerJSONLBatch, valid map[int]bool, i, total int, byLayer map[int]*changestack.LayerDiagramsIn, files map[string]bool) (ok bool) {
	raw, err := extractJSON(out)
	if err != nil {
		p.opts.progress(fmt.Sprintf("diagrams batch %d/%d produced no JSON: %v", i+1, total, err))
		return false
	}
	result, err := DecodeDiagrams(raw, valid)
	if err != nil {
		p.opts.progress(fmt.Sprintf("diagrams batch %d/%d invalid output: %v", i+1, total, err))
		return false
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
	return true
}
