package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
)

//go:embed prompts/diagrams.txt
var diagramsPrompt string

// DiagramsPass draws per-layer sequence diagrams from the validated
// grouping (QALAMIO-55 — its own pass, so a slow describe no longer
// blocks diagrams and retry/log granularity is independent). Diagrams
// enhance: any failure soft-fails the pass row (kept visible with its
// retry affordance) and leaves the run healthy; the merge proceeds with
// whatever diagrams exist.
type DiagramsPass struct{}

// Name, Title, and Label are data on the pass (QALAMIO-67); the registry
// in pass.go reads them so no call site duplicates display names.
func (DiagramsPass) Name() PassName { return PassDiagrams }
func (DiagramsPass) Title() string  { return "Diagrams" }
func (DiagramsPass) Label() string  { return "diagrams" }

// Run draws sequence diagrams and stashes them for the merge. It always
// reports nil: failures soft-fail the pass row, never the run.
func (DiagramsPass) Run(ctx context.Context, env passEnv) error {
	p := env.p
	st := env.st
	runner := p.execFor(PassDiagrams, env.runners[PassDiagrams])
	p.startPass(PassDiagrams)
	p.opts.progress("drawing sequence diagrams (AI agent)")
	doc, err := loadStagedLayerContext(st)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return nil
	}
	validIDs := make(map[int]bool, len(doc.Layers))
	for _, l := range doc.Layers {
		validIDs[l.ID] = true
	}
	diagramsWith, diagramsElided := layerContextCoverage(doc)
	docRaw, err := json.Marshal(doc)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("render layer context: %w", err))
		return nil
	}
	layersVal, err := p.promptPayload(PassDiagrams, runner, st, "diagrams-layers.json", docRaw)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("cannot stage layer context: %w", err))
		return nil
	}
	prompt := withFileRefNotice(runner, renderRunPrompt(runner, st, diagramsPrompt, map[string]string{
		"__LAYERS_JSON__": layersVal,
	}, promptReadFiles(runner, layersVal)...))
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassDiagrams, diagramsWith, diagramsElided)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass: %w", PassDiagrams, err))
		return nil
	}
	raw, err := extractJSON(out)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass: %w", PassDiagrams, err))
		return nil
	}
	diags, err := DecodeDiagrams(raw, validIDs)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass produced invalid output: %w", PassDiagrams, err))
		return nil
	}
	p.mu.Lock()
	p.layerDiagrams = diags
	p.mu.Unlock()
	p.finishPass(PassDiagrams)
	p.opts.progress(fmt.Sprintf("diagrams drawn for %d layers", len(diags)))
	return nil
}
