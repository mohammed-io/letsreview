package layergen

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

//go:embed prompts/layering.txt
var layeringPrompt string

//go:embed prompts/findings.txt
var findingsPrompt string

// Result carries the written artifact paths.
type Result struct {
	LayersPath   string
	FindingsPath string
}

// Options configures a pipeline run.
type Options struct {
	RepoPath string
	// BaseRef optionally reviews a branch range (e.g. "main...HEAD")
	// instead of the working tree — the same scope the server would use.
	BaseRef string
	// OutDir receives layers-output.json and findings-output.json. Required.
	OutDir string
	// Bin / Model override the agent CLI (else LAYER_BIN / LAYER_MODEL env).
	Bin   string
	Model string
	// Timeout bounds each agent pass (default 30m).
	Timeout time.Duration
	// Progress receives human-readable status lines (may be nil).
	Progress func(string)
}

func (o Options) progress(msg string) {
	if o.Progress != nil {
		o.Progress(msg)
	}
}

func (o Options) diffRequest() gitdiff.Request {
	if o.BaseRef != "" {
		return gitdiff.Request{Mode: gitdiff.ModeRefs, BaseRef: o.BaseRef}
	}
	return gitdiff.Request{Mode: gitdiff.ModeWorking}
}

// Generate runs the layering pass (and the findings pass on top of it) and
// writes layers-output.json + findings-output.json into OutDir. The JSON is
// schema-validated with the same loaders the server uses before anything is
// written, so a malformed agent reply never reaches the UI.
func Generate(ctx context.Context, opts Options) (Result, error) {
	if opts.RepoPath == "" {
		return Result{}, fmt.Errorf("repo path is required")
	}
	if opts.OutDir == "" {
		return Result{}, fmt.Errorf("output directory is required")
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return Result{}, fmt.Errorf("create output dir: %w", err)
	}

	// 1. Render the review diff exactly as the server would see it.
	opts.progress("rendering diff")
	raw, err := gitdiff.Raw(ctx, opts.diffRequest())
	if err != nil {
		return Result{}, fmt.Errorf("render diff: %w", err)
	}
	if strings.TrimSpace(raw) == "" {
		return Result{}, fmt.Errorf("no differences found for this review scope")
	}
	tmp, err := os.CreateTemp("", "letsreview-diff-*.diff")
	if err != nil {
		return Result{}, fmt.Errorf("create temp diff: %w", err)
	}
	diffPath := tmp.Name()
	defer os.Remove(diffPath)
	if _, err := tmp.WriteString(raw); err != nil {
		tmp.Close()
		return Result{}, fmt.Errorf("write temp diff: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Result{}, fmt.Errorf("write temp diff: %w", err)
	}

	runner := RunnerConfig{Bin: opts.Bin, Model: opts.Model, DiffPath: diffPath, Timeout: opts.Timeout}

	// 2. Layering pass.
	opts.progress("layering pass (AI agent) — this can take a few minutes")
	out, err := runner.run(ctx, strings.ReplaceAll(layeringPrompt, "__DIFF_PATH__", diffPath))
	if err != nil {
		return Result{}, fmt.Errorf("layering pass: %w", err)
	}
	layersJSON, err := extractJSON(out)
	if err != nil {
		return Result{}, fmt.Errorf("layering pass: %w", err)
	}
	if _, err := changestack.LoadLayersJSONReader(string(layersJSON)); err != nil {
		return Result{}, fmt.Errorf("layering pass produced invalid JSON: %w", err)
	}
	layersPath := filepath.Join(opts.OutDir, "layers-output.json")
	if err := writeJSONFile(layersPath, layersJSON); err != nil {
		return Result{}, err
	}
	opts.progress("layers written to " + layersPath)

	// 3. Findings pass (diagrams, blast radius, inline findings).
	opts.progress("findings pass (AI agent)")
	prompt := findingsPrompt
	prompt = strings.ReplaceAll(prompt, "__DIFF_PATH__", diffPath)
	prompt = strings.ReplaceAll(prompt, "__LAYERS_PATH__", layersPath)
	out, err = runner.run(ctx, prompt)
	if err != nil {
		return Result{LayersPath: layersPath}, fmt.Errorf("findings pass: %w", err)
	}
	findingsJSON, err := extractJSON(out)
	if err != nil {
		return Result{LayersPath: layersPath}, fmt.Errorf("findings pass: %w", err)
	}
	if _, err := changestack.LoadFindingsJSONReader(string(findingsJSON)); err != nil {
		return Result{LayersPath: layersPath}, fmt.Errorf("findings pass produced invalid JSON: %w", err)
	}
	findingsPath := filepath.Join(opts.OutDir, "findings-output.json")
	if err := writeJSONFile(findingsPath, findingsJSON); err != nil {
		return Result{LayersPath: layersPath}, err
	}
	opts.progress("findings written to " + findingsPath)

	return Result{LayersPath: layersPath, FindingsPath: findingsPath}, nil
}

func writeJSONFile(path string, data []byte) error {
	pretty := &strings.Builder{}
	if err := jsonIndent(pretty, data); err != nil {
		return fmt.Errorf("format JSON: %w", err)
	}
	if err := os.WriteFile(path, []byte(pretty.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
