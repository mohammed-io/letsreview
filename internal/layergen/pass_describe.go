package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

//go:embed prompts/describe.txt
var describePrompt string

// DescribePass runs the prose pass over the validated grouping: per-hunk
// change summaries with attention severities, per-file one-liners, and
// the run's two-sentence overview summary, merged into layers-output.json
// with the grouping untouched.
type DescribePass struct{}

// Name, Title, and Label are data on the pass (QALAMIO-67); the registry
// in pass.go reads them so no call site duplicates display names.
func (DescribePass) Name() PassName { return PassDescribe }
func (DescribePass) Title() string  { return "Summaries" }
func (DescribePass) Label() string  { return "describe" }

// Run describes the validated grouping: it stages a compact per-file
// context (manifest id, layer, hunk sketch), merges everything into
// layers-output.json (grouping untouched), and restages it. Unknown file
// ids fail the pass; unusable summaries drop with a note.
func (DescribePass) Run(ctx context.Context, env passEnv) error {
	p := env.p
	st := env.st
	runner := p.execFor(PassDescribe, env.runners[PassDescribe])
	p.startPass(PassDescribe)
	p.opts.progress(fmt.Sprintf("describing %d files (AI agent)", len(p.manifest.Files)))
	bounded, err := os.ReadFile(st.DiffPath)
	if err != nil {
		return p.failPass(PassDescribe, fmt.Errorf("read staged diff: %w", err))
	}
	stagedLayers, err := stagedLayersPath(st)
	if err != nil {
		return p.failPass(PassDescribe, err)
	}
	layersRaw, err := os.ReadFile(stagedLayers)
	if err != nil {
		return p.failPass(PassDescribe, fmt.Errorf("read staged layers: %w", err))
	}
	hydrated, err := changestack.LoadLayersJSONReader(string(layersRaw))
	if err != nil {
		return p.failPass(PassDescribe, fmt.Errorf("staged layers invalid: %w", err))
	}
	descJSON, describeWith, describeElided := describeContextJSON(string(bounded), p.manifest, hydrated)
	payload, err := p.promptPayload(PassDescribe, runner, st, "describe-context.json", descJSON)
	if err != nil {
		return p.failPass(PassDescribe, fmt.Errorf("stage describe context: %w", err))
	}
	prompt := withPromptContract(runner, PassDescribe, true, withFileRefNotice(runner, renderRunPrompt(runner, st, describePrompt, map[string]string{
		"__DESCRIBE_CONTEXT__": payload,
	}, promptReadFiles(runner, payload)...)))
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return p.failPass(PassDescribe, fmt.Errorf("%s pass: %w", PassDescribe, err))
	}
	p.emitCoverage(PassDescribe, describeWith, describeElided)
	var described DescribeOutput
	wal := readWAL(st)
	if walCapable(runner) {
		// The WAL is the only source of truth for WAL-capable runners.
		if !walHasPassRows(wal, PassDescribe) {
			return p.failPass(PassDescribe, walMissingRowsError(runner, PassDescribe))
		}
		diag := func(msg string) { p.opts.progress(msg) }
		var err error
		if described, err = FoldDescribe(wal, p.manifest, diag); err != nil {
			return p.failPass(PassDescribe, fmt.Errorf("describe pass produced invalid output: %w", err))
		}
	} else {
		// Non-WAL transports (read-only codex, test fakes) answer with one
		// JSON document on stdout — their primary transport.
		raw, err := extractJSON(out)
		if err != nil {
			return p.failPass(PassDescribe, fmt.Errorf("%s pass: %w", PassDescribe, err))
		}
		if described, err = DecodeDescribe(raw); err != nil {
			return p.failPass(PassDescribe, fmt.Errorf("describe pass produced invalid output: %w", err))
		}
	}
	// Supplementary summaries are sanitized, not strictly validated:
	// unusable entries drop with a note while unknown ids fail the pass.
	files := make([]GroupingFile, 0, len(described.Files))
	for _, f := range described.Files {
		files = append(files, GroupingFile{ID: f.ID, Summary: f.Summary, Summaries: f.Summaries})
	}
	if err := sanitizeFileSummaries(p.manifest, files, string(PassDescribe), p.opts.progress); err != nil {
		return p.failPass(PassDescribe, err)
	}
	merged, err := ApplyDescribeOutput(layersRaw, p.manifest, DescribeOutput{Files: describeFiles(files), Summary: described.Summary}, p.opts.progress)
	if err != nil {
		return p.failPass(PassDescribe, err)
	}
	layersPath := filepath.Join(p.runArtifactDir(), "layers-output.json")
	if err := writeJSONFile(layersPath, merged); err != nil {
		return p.failPass(PassDescribe, err)
	}
	if _, err := stageLayersFile(st, merged); err != nil {
		return p.failPass(PassDescribe, err)
	}
	p.setResult(Result{LayersPath: layersPath})
	p.finishPass(PassDescribe)
	p.opts.progress("summaries written")
	return nil
}

// sketchEntry mirrors one hunkSketchJSON element for splicing.
type sketchEntry struct {
	ID        string            `json:"id"`
	Hunks     []json.RawMessage `json:"hunks"`
	MoreHunks int               `json:"moreHunks,omitempty"`
}

// describeContextJSON renders what the describe pass summarizes from: per
// file its manifest id, layer, and hunk sketch (new-file ranges plus
// changed lines, truncated). Derived from the bounded model-facing diff,
// so prompt size stays within the diff budget. Sketch hunks splice
// verbatim — one serialization, no re-modeling. It also returns the input
// coverage the rendered context implies: manifest files whose sketches
// carry hunks versus manifest files the context elided (no entry or an
// empty hunks list — logs, generated dumps, budget drops), so the pass can
// report what the model actually saw (QALAMIO-62).
func describeContextJSON(bounded string, m DiffManifest, hydrated *changestack.LayersJSON) (jsonBytes []byte, withContent, elided int) {
	titleOf := make(map[int]string, len(hydrated.Layers))
	descOf := make(map[int]string, len(hydrated.Layers))
	layerOf := make(map[string]int)
	for _, l := range hydrated.Layers {
		titleOf[l.ID] = l.Title
		descOf[l.ID] = l.Description
		for _, f := range l.Files {
			layerOf[f.Path] = l.ID
		}
	}
	byPath := make(map[string]ManifestFile, len(m.Files))
	for _, mf := range m.Files {
		byPath[mf.Path] = mf
	}
	var sketches []sketchEntry
	if err := json.Unmarshal(hunkSketchJSON(bounded, m), &sketches); err != nil {
		sketches = nil
	}
	sketchByID := make(map[string]*sketchEntry, len(sketches))
	for i := range sketches {
		sketchByID[sketches[i].ID] = &sketches[i]
	}
	var b strings.Builder
	b.WriteString("[")
	first := true
	for _, f := range gitdiff.ParseUnified(bounded) {
		if f.Path == "" {
			continue
		}
		mf, ok := byPath[f.Path]
		if !ok {
			continue
		}
		if !first {
			b.WriteString(",")
		}
		first = false
		lid := layerOf[f.Path]
		fmt.Fprintf(&b, `{"id":%s,"layer":%d,"layerTitle":%s,"layerDescription":%s,"hunks":`,
			quoteJSON(mf.ID), lid, quoteJSON(titleOf[lid]), quoteJSON(descOf[lid]))
		hunks := 0
		if sk, ok := sketchByID[mf.ID]; ok && sk.Hunks != nil {
			hunks = len(sk.Hunks)
			b.WriteString("[")
			for i, h := range sk.Hunks {
				if i > 0 {
					b.WriteString(",")
				}
				b.Write(h)
			}
			b.WriteString("]")
		} else {
			b.WriteString("[]")
		}
		if hunks > 0 {
			withContent++
		}
		b.WriteString("}")
	}
	b.WriteString("]")
	return []byte(b.String()), withContent, len(m.Files) - withContent
}

// describeFiles converts sanitized grouping files back to describe shape.
func describeFiles(files []GroupingFile) []DescribeFile {
	out := make([]DescribeFile, 0, len(files))
	for _, f := range files {
		out = append(out, DescribeFile{ID: f.ID, Summary: f.Summary, Summaries: f.Summaries})
	}
	return out
}

// stagedLayersPath locates the staged layers copy for passes that run
// after grouping (describe reads it; restoreLayers re-adopts it).
func stagedLayersPath(st stagedRun) (string, error) {
	path := filepath.Join(st.InputsDir, "layers.json")
	if !fileExists(path) {
		return "", fmt.Errorf("staged layers not found (layering must land first)")
	}
	return path, nil
}
