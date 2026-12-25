package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

//go:embed prompts/layering.txt
var layeringPrompt string

// LayeringPass runs the lean grouping pass: one small model call groups
// the whole diff into capability layers, Go validates the grouping and
// hydrates every deterministic field, and model omissions are backfilled
// instead of failing the pass. Downstream passes consume the staged
// grouping it leaves behind.
type LayeringPass struct{}

// Name, Title, and Label are data on the pass (QALAMIO-67); the registry
// in pass.go reads them so no call site duplicates display names.
func (LayeringPass) Name() PassName { return PassLayers }
func (LayeringPass) Title() string  { return "Layering" }
func (LayeringPass) Label() string  { return "layering" }

// Run layers the diff in a single model call, validates the grouping
// against the manifest (one membership per file, no invented IDs, nothing
// omitted), and hydrates the public layers artifact with every
// deterministic field — counts, statuses, totals, and layer IDs come from
// Go, never the model. The response is ids-only by design (see
// layering.txt): prose — hunk summaries, one-liners, the overview summary,
// diagrams — is the describe pass's job, so this call stays small and fast
// on branch-wide diffs. Invalid grouping fails the pass; there is no
// repair call. It writes layers-output.json and stages a copy into the
// run's private inputs.
func (LayeringPass) Run(ctx context.Context, env passEnv) error {
	p := env.p
	st := env.st
	runner := p.execFor(PassLayers, env.runners[PassLayers])
	p.startPass(PassLayers)
	p.opts.progress(fmt.Sprintf("layering %d files (single pass)", len(p.manifest.Files)))
	// Bulky payloads ride staged @-references on agy (see bootstrap.go):
	// the agent may read only its index file under the injected policy.
	// Commands, other tools, and repository searches remain prohibited.
	indexVal, err := p.promptPayload(PassLayers, runner, st, "layering-index.json", fileIndexJSON(p.manifest.Files))
	if err != nil {
		return p.failPass(PassLayers, fmt.Errorf("stage layering index: %w", err))
	}
	prompt := renderRunPrompt(runner, st, layeringPrompt, map[string]string{
		"__FILE_INDEX__": indexVal,
	}, promptReadFiles(runner, indexVal)...)
	prompt = withPromptContract(runner, PassLayers, true, withFileRefNotice(runner, prompt))
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return p.failPass(PassLayers, fmt.Errorf("%s pass: %w", PassLayers, err))
	}
	var hydrated *changestack.LayersJSON
	wal := readWAL(st)
	switch {
	case walCapable(runner):
		// The WAL is the only source of truth for WAL-capable runners: a
		// result file without this pass's rows is a pass failure naming
		// the missing rows, never a stdout parse.
		if !walHasPassRows(wal, PassLayers) {
			return p.failPass(PassLayers, walMissingRowsError(runner, PassLayers))
		}
		diag := func(msg string) { p.opts.progress(msg) }
		var err error
		if _, hydrated, err = FoldGrouping(wal, p.manifest, diag); err != nil {
			return p.failPass(PassLayers, fmt.Errorf("layering pass produced invalid grouping output: %w", err))
		}
	default:
		// Non-WAL transports (read-only codex, test fakes) answer with one
		// JSON document on stdout — their primary transport, not a fallback.
		raw, err := extractJSON(out)
		if err != nil {
			return p.failPass(PassLayers, fmt.Errorf("%s pass: %w", PassLayers, err))
		}
		grouping, err := DecodeGrouping(raw)
		if err != nil {
			return p.failPass(PassLayers, fmt.Errorf("layering pass produced invalid grouping output: %w", err))
		}
		// The model drops a file now and then (one omission in 359). Backfill
		// omissions into Additional changes instead of failing the pass —
		// then reattach any test files by affinity before validation.
		if placed := backfillMissingFiles(p.manifest, &grouping); len(placed) > 0 {
			p.opts.progress(fmt.Sprintf("layering: placed %d unassigned files into Additional changes", len(placed)))
		}
		// The model still buckets lookalike paths (e2e specs, unit tests) into
		// test-only layers instead of sitting them beside the behavior they
		// verify. Reattach them deterministically before validation.
		if n := attachTestsToBehavior(p.manifest, &grouping); n > 0 {
			p.opts.progress(fmt.Sprintf("layering: attached %d test files to the behavior they verify", n))
		}
		// Wrong ids must not fail the pass: validation drops unknown ids,
		// duplicate memberships, and emptied layers with warnings. Omissions
		// were already swept into Additional changes above.
		ValidateGrouping(p.manifest, &grouping, func(msg string) {
			p.opts.progress("layering: " + msg)
		})
		hydrated, err = HydrateLayersJSON(p.manifest, grouping)
		if err != nil {
			return p.failPass(PassLayers, err)
		}
	}
	layersBytes, err := json.Marshal(hydrated)
	if err != nil {
		return p.failPass(PassLayers, fmt.Errorf("render layers output: %w", err))
	}
	layersPath := filepath.Join(p.runArtifactDir(), "layers-output.json")
	if err := writeJSONFile(layersPath, layersBytes); err != nil {
		return p.failPass(PassLayers, err)
	}
	if _, err := stageLayersFile(st, layersBytes); err != nil {
		return p.failPass(PassLayers, err)
	}
	if err := p.stageLayerContext(st, layersBytes); err != nil {
		return p.failPass(PassLayers, err)
	}
	p.mu.Lock()
	layerByFile := map[string]int{}
	for _, l := range hydrated.Layers {
		for _, f := range l.Files {
			layerByFile[f.Path] = l.ID
		}
	}
	p.layerByFile = layerByFile
	p.mu.Unlock()
	p.republishFindingsWithLayers()
	p.finishPass(PassLayers)
	p.setResult(Result{LayersPath: layersPath})
	p.opts.progress("layers written")
	return nil
}
