package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

//go:embed prompts/layering.txt
var layeringPrompt string

//go:embed prompts/security.txt
var securityPrompt string

//go:embed prompts/review.txt
var reviewPrompt string

//go:embed prompts/review-policy.txt
var reviewPolicy string

// renderPrompt prepends the shared review security policy to a pass prompt
// exactly once and substitutes the pass's placeholder values. Every pass
// renders through this function so the policy can never drift out of a
// prompt, and placeholders left over from an editing mistake fail loudly
// in the rendered text instead of silently reaching the model.
func renderPrompt(tmpl string, vals map[string]string) string {
	body := tmpl
	for k, v := range vals {
		body = strings.ReplaceAll(body, k, v)
	}
	return reviewPolicy + "\n" + body
}

// Result carries the written artifact paths. FindingsPath is the merged
// security+review output the server consumes via --findings-json; the
// per-pass SecurityPath and ReviewPath keep the individual shapes.
type Result struct {
	LayersPath   string
	SecurityPath string
	ReviewPath   string
	FindingsPath string
}

// Outcome is one pipeline run: the artifacts plus the per-pass states with
// their timings, so callers can report how fast each step generated.
type Outcome struct {
	Result Result
	Passes []PassState
}

// Options configures a pipeline run.
type Options struct {
	RepoPath string
	// BaseRef optionally reviews a branch range (e.g. "main...HEAD")
	// instead of the working tree — the same scope the server would use.
	BaseRef string
	// DiffFile reads the review diff from a file (e.g. diff-example2)
	// instead of git. Useful for replaying a captured diff.
	DiffFile string
	// OutDir receives the pass artifacts. Required.
	OutDir string
	// Bin / Model are the shared harness + model defaults for every pass
	// (else LAYER_BIN / LAYER_MODEL env). Each pass below overrides them.
	Bin   string
	Model string
	// LayersBin / LayersModel override the fast grouping pass
	// (else LAYERS_BIN / LAYERS_MODEL env).
	LayersBin   string
	LayersModel string
	// SecurityBin / SecurityModel override the security pass
	// (else SECURITY_BIN / SECURITY_MODEL env).
	SecurityBin   string
	SecurityModel string
	// ReviewBin / ReviewModel override the strict code-review pass
	// (else REVIEW_BIN / REVIEW_MODEL env).
	ReviewBin   string
	ReviewModel string
	// SecondOpinion selects when corroborating second-opinion passes run
	// (off|auto|always; empty means auto). The per-pass second-opinion
	// models are parsed and validated now; their execution arrives with
	// the corroboration work in a later task.
	SecondOpinion  SecondOpinionMode
	SecuritySecond SecondOpinionConfig
	ReviewSecond   SecondOpinionConfig
	// Timeout bounds each agent pass (default 30m).
	Timeout time.Duration
	// Progress receives human-readable status lines (may be nil).
	Progress func(string)
	// OnPass observes pass completions (done or failed) with the pass's
	// latest state. The server uses it to refresh its stack cache as soon
	// as one pass lands; it must not block.
	OnPass func(PassState)
	// Exec overrides the subprocess adapter per pass. Tests use it to
	// inject fake runners; when nil the RunnerConfig subprocess runs.
	Exec map[PassName]AgentRunner
}

func (o Options) progress(msg string) {
	if o.Progress != nil {
		o.Progress(msg)
	}
}

func (o Options) diffRequest() gitdiff.Request {
	if o.BaseRef != "" {
		return gitdiff.Request{RepoPath: o.RepoPath, Mode: gitdiff.ModeRefs, BaseRef: o.BaseRef}
	}
	return gitdiff.Request{RepoPath: o.RepoPath, Mode: gitdiff.ModeWorking}
}

// runners resolves the agent adapter per pass. Harness and model switch per
// pass via flags (per-pass, else shared) or env (per-pass, else shared);
// every pass defaults to agy/gemini. scratchDir is the agent-writable
// per-run directory (empty before staging / for display-only use).
func (o Options) runners(diffPath, scratchDir string) map[PassName]RunnerConfig {
	timeout := o.Timeout
	if timeout <= 0 {
		timeout = DefaultTime
	}
	mk := func(bin, model, passBinEnv, passModelEnv, fallbackBin, fallbackModel string) RunnerConfig {
		return RunnerConfig{
			Bin:      PickBin(bin, o.Bin, passBinEnv, "LAYER_BIN", fallbackBin),
			Model:    PickModel(model, o.Model, passModelEnv, "LAYER_MODEL", fallbackModel),
			DiffPath: diffPath,
			WorkspaceDir: func() string {
				if diffPath == "" {
					return ""
				}
				return filepath.Dir(diffPath)
			}(),
			ScratchDir: scratchDir,
			RepoPath:   o.RepoPath,
			Timeout:    timeout,
		}
	}
	return map[PassName]RunnerConfig{
		PassLayers:   mk(o.LayersBin, o.LayersModel, "LAYERS_BIN", "LAYERS_MODEL", DefaultLayersBin, DefaultLayersModel),
		PassSecurity: mk(o.SecurityBin, o.SecurityModel, "SECURITY_BIN", "SECURITY_MODEL", DefaultBin, DefaultModel),
		PassReview:   mk(o.ReviewBin, o.ReviewModel, "REVIEW_BIN", "REVIEW_MODEL", DefaultBin, DefaultModel),
	}
}

// validateRunners enforces the review-only policy before any launch: every
// configured harness (primary and second-opinion) must be one whose
// installed CLI can actually enforce read-only execution, the
// second-opinion mode must be known, and second-opinion reasoning must be
// supported by its harness. Unsupported configuration fails closed here.
func (o Options) validateRunners() error {
	if _, err := ParseSecondOpinionMode(string(o.SecondOpinion)); err != nil {
		return err
	}
	runners := o.runners("", "")
	seen := map[string]bool{}
	for _, r := range runners {
		if seen[r.Bin] {
			continue
		}
		seen[r.Bin] = true
		if _, err := harnessCaps(r.Bin); err != nil {
			return err
		}
	}
	for _, cfg := range []SecondOpinionConfig{o.SecuritySecond, o.ReviewSecond} {
		if cfg == (SecondOpinionConfig{}) {
			// Unset: main.go resolves the documented defaults before
			// dispatch; nothing to validate here.
			continue
		}
		caps, err := harnessCaps(cfg.Bin)
		if err != nil {
			return fmt.Errorf("second-opinion harness: %w", err)
		}
		if !caps.SupportsReasoning(cfg.Reasoning) {
			return fmt.Errorf("second-opinion harness %s does not support reasoning %q", caps.Name, cfg.Reasoning)
		}
	}
	return nil
}

// renderDiff returns the review diff text, either from --diff-file or from
// git exactly as the server would see it.
func (o Options) renderDiff(ctx context.Context) (string, error) {
	if o.DiffFile != "" {
		raw, err := os.ReadFile(o.DiffFile)
		if err != nil {
			return "", fmt.Errorf("read diff file: %w", err)
		}
		if strings.TrimSpace(string(raw)) == "" {
			return "", fmt.Errorf("no differences found in %s", o.DiffFile)
		}
		return string(raw), nil
	}
	if o.RepoPath == "" {
		return "", fmt.Errorf("repo path is required")
	}
	raw, err := gitdiff.Raw(ctx, o.diffRequest())
	if err != nil {
		return "", fmt.Errorf("render diff: %w", err)
	}
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("no differences found for this review scope")
	}
	return raw, nil
}

// Generate runs the three review passes — fast layering, whole-diff security
// analysis, strict code review — and writes layers-output.json,
// security-output.json, review-output.json plus the merged findings-output.json
// the server consumes via --findings-json. It returns the per-pass states
// with timings alongside the artifact paths.
func Generate(ctx context.Context, opts Options) (Outcome, error) {
	return NewPipeline(opts).Run(ctx)
}

// Run executes the pipeline to completion, driving each pass through
// pending → running → done|failed and recording harness, model, and timing
// per pass. Passes run in order; a failure stops the pipeline (Retry resumes
// from the failed pass).
func (p *Pipeline) Run(ctx context.Context) (Outcome, error) {
	if p.opts.OutDir == "" {
		return Outcome{}, fmt.Errorf("output directory is required")
	}
	if err := os.MkdirAll(p.opts.OutDir, 0o755); err != nil {
		return Outcome{}, fmt.Errorf("create output dir: %w", err)
	}
	if err := p.opts.validateRunners(); err != nil {
		return p.outcome(), err
	}

	p.opts.progress("rendering diff")
	raw, st, reviewCtx, manifest, err := p.stageInputs(ctx)
	if err != nil {
		return p.outcome(), err
	}
	defer st.remove()
	// A run owns an immutable snapshot: its identity and exact bytes are
	// persisted so a retry reviews the same diff even if the working tree
	// moved on. Refresh (a new Run) deliberately starts a new snapshot.
	snap := RunSnapshot{
		RunID:      newRunID(),
		DiffHash:   HashDiff(raw),
		PolicyHash: policyHash(),
		BaseRef:    p.opts.BaseRef,
		CreatedAt:  time.Now().UTC(),
	}
	_ = persistSnapshot(p.opts.OutDir, snap, st.InputsDir)
	p.mu.Lock()
	p.diffHash = snap.DiffHash
	p.snapshot = snap
	p.reviewCtx = reviewCtx
	p.manifest = manifest
	p.reg = buildEvidenceRegistry(reviewCtx)
	p.mu.Unlock()

	if err := p.opts.validateRunners(); err != nil {
		return p.outcome(), err
	}

	runners := p.opts.runners(st.DiffPath, st.ScratchDir)

	// All three passes start from the same snapshot and run concurrently
	// (three passes = the per-run budget). They are independent: security
	// and review consume the staged diff + manifest only and never wait
	// for grouping, so a layer failure cannot hide validated findings.
	p.opts.progress("running layering, security, and review passes (AI agents)")
	var wg sync.WaitGroup
	errs := make([]error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if _, err := p.doLayers(ctx, p.execFor(PassLayers, runners[PassLayers]), st); err != nil {
			errs[0] = err
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := p.doSecurity(ctx, p.execFor(PassSecurity, runners[PassSecurity]), st); err != nil {
			errs[1] = err
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := p.doReview(ctx, p.execFor(PassReview, runners[PassReview]), st); err != nil {
			errs[2] = err
		}
	}()
	wg.Wait()
	// Findings publish even when a sibling pass failed: the merge runs
	// first, then the run error (if any) still drives the failed state.
	mergeErr := p.doMerge()
	if err := errors.Join(errs...); err != nil {
		return p.outcome(), err
	}
	if mergeErr != nil {
		return p.outcome(), mergeErr
	}

	p.markDone()
	return p.outcome(), nil
}

// Retry re-runs the pipeline starting at the given pass (or at the first
// non-done pass when empty), keeping upstream artifacts. It fails if a
// pass is currently running. The retry reviews the same immutable
// snapshot — never a fresh render of a changed working tree.
func (p *Pipeline) Retry(ctx context.Context, from PassName) (Outcome, error) {
	p.mu.Lock()
	for _, s := range p.passes {
		if s.Status == PassRunning {
			p.mu.Unlock()
			return p.outcomeLocked(), fmt.Errorf("pipeline is already running")
		}
	}
	start := len(p.passes)
	if from != "" {
		found := false
		for i, s := range p.passes {
			if s.Name == from {
				start = i
				found = true
				break
			}
		}
		if !found {
			p.mu.Unlock()
			return p.outcomeLocked(), fmt.Errorf("unknown pass %q", from)
		}
	} else {
		for i, s := range p.passes {
			if s.Status != PassDone {
				start = i
				break
			}
		}
		if start >= len(p.passes) {
			p.mu.Unlock()
			return p.outcomeLocked(), nil
		}
	}
	for i := start; i < len(p.passes); i++ {
		p.passes[i].Status = PassPending
		p.passes[i].Error = ""
	}
	p.done = false
	p.runErr = nil
	res := p.result
	p.mu.Unlock()

	// Upstream artifact required by the tail must exist; otherwise fall
	// back to a full run.
	if start >= 1 && !fileExists(res.LayersPath) {
		return p.Run(ctx)
	}

	if err := p.opts.validateRunners(); err != nil {
		return p.outcome(), err
	}

	// A retry reviews the SAME snapshot: the persisted diff bytes of the
	// run that produced the existing artifacts, never a fresh render of a
	// possibly-changed working tree. Without a usable snapshot the retry
	// falls back to a full fresh run.
	p.mu.Lock()
	snap := p.snapshot
	p.mu.Unlock()
	if snap.RunID == "" {
		latest, diffPath, ok := latestSnapshot(p.opts.OutDir)
		if ok {
			rawBytes, err := os.ReadFile(diffPath)
			if err == nil && verifySnapshotBytes(latest, rawBytes) == nil {
				snap = latest
			}
		}
	}
	if snap.RunID == "" {
		return p.Run(ctx)
	}
	rawBytes, err := os.ReadFile(filepath.Join(runsRoot(p.opts.OutDir), snap.RunID, "review.diff"))
	if err != nil {
		return p.Run(ctx)
	}
	if err := verifySnapshotBytes(snap, rawBytes); err != nil {
		return p.outcome(), err
	}
	st, reviewCtx, manifest, err := p.stageInputsFromRaw(string(rawBytes))
	if err != nil {
		return p.outcome(), err
	}
	defer st.remove()
	p.mu.Lock()
	p.diffHash = snap.DiffHash
	p.snapshot = snap
	p.reviewCtx = reviewCtx
	p.manifest = manifest
	p.reg = buildEvidenceRegistry(reviewCtx)
	p.mu.Unlock()

	runners := p.opts.runners(st.DiffPath, st.ScratchDir)
	var wg sync.WaitGroup
	errs := make([]error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if start > 0 {
			rawLayers, err := os.ReadFile(res.LayersPath)
			if err != nil {
				errs[0] = fmt.Errorf("read layers output for staging: %w", err)
				return
			}
			stagedLayers, err := stageLayersFile(st, rawLayers)
			if err != nil {
				errs[0] = err
				return
			}
			if err := p.restoreLayers(stagedLayers); err != nil {
				errs[0] = err
			}
			return
		}
		if _, err := p.doLayers(ctx, p.execFor(PassLayers, runners[PassLayers]), st); err != nil {
			errs[0] = err
		}
	}()
	go func() {
		defer wg.Done()
		if start > 1 {
			return
		}
		if _, err := p.doSecurity(ctx, p.execFor(PassSecurity, runners[PassSecurity]), st); err != nil {
			errs[1] = err
		}
	}()
	go func() {
		defer wg.Done()
		if start > 2 {
			return
		}
		if _, err := p.doReview(ctx, p.execFor(PassReview, runners[PassReview]), st); err != nil {
			errs[2] = err
		}
	}()
	wg.Wait()
	// Findings publish even when a sibling pass failed: the merge runs
	// first, then the run error (if any) still drives the failed state.
	mergeErr := p.doMerge()
	if err := errors.Join(errs...); err != nil {
		return p.outcome(), err
	}
	if mergeErr != nil {
		return p.outcome(), mergeErr
	}

	p.markDone()
	return p.outcome(), nil
}

// doLayers runs the fast grouping pass, decodes the compact grouping
// output, validates it against the manifest (one membership per file, no
// invented IDs, nothing omitted), and hydrates the public layers artifact
// with every deterministic field — counts, statuses, totals, and layer IDs
// come from Go, never the model. Invalid grouping fails the pass; there is
// no repair call. It writes layers-output.json, stages a copy into the
// run's private inputs, and returns the staged layers path.
func (p *Pipeline) doLayers(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	groupingJSON, err := p.execPass(ctx, PassLayers, runner, renderPrompt(layeringPrompt, map[string]string{
		"__DIFF_PATH__":     st.DiffPath,
		"__MANIFEST_PATH__": filepath.Join(st.InputsDir, "manifest.json"),
	}))
	if err != nil {
		return "", err
	}
	grouping, err := DecodeGrouping(groupingJSON)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("layering pass produced invalid grouping output: %w", err))
	}
	if err := ValidateGrouping(p.manifest, grouping); err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("layering grouping disagreed with the diff: %w", err))
	}
	hydrated, err := HydrateLayersJSON(p.manifest, grouping)
	if err != nil {
		return "", p.failPass(PassLayers, err)
	}
	layersBytes, err := json.Marshal(hydrated)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("render layers output: %w", err))
	}
	layersPath := filepath.Join(p.opts.OutDir, "layers-output.json")
	if err := writeJSONFile(layersPath, layersBytes); err != nil {
		return "", p.failPass(PassLayers, err)
	}
	if _, err := stageLayersFile(st, layersBytes); err != nil {
		return "", p.failPass(PassLayers, err)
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
	p.opts.progress("layers written to " + layersPath)
	return layersPath, nil
}

// restoreLayers re-adopts a persisted layers artifact on a retry that
// keeps upstream work: grouping facts are re-derived from the artifact
// instead of re-asking the model.
func (p *Pipeline) restoreLayers(stagedLayersPath string) error {
	raw, err := os.ReadFile(stagedLayersPath)
	if err != nil {
		return fmt.Errorf("read staged layers: %w", err)
	}
	layers, err := changestack.LoadLayersJSONReader(string(raw))
	if err != nil {
		return fmt.Errorf("staged layers invalid: %w", err)
	}
	layerByFile := map[string]int{}
	for _, l := range layers.Layers {
		for _, f := range l.Files {
			layerByFile[f.Path] = l.ID
		}
	}
	p.mu.Lock()
	p.layerByFile = layerByFile
	p.mu.Unlock()
	p.republishFindingsWithLayers()
	p.opts.progress("layers restored from the original snapshot")
	return nil
}

// republishFindingsWithLayers rewrites already-landed security/review
// artifacts with the final layer assignment. Findings that landed before
// grouping carry layer id 0 until this runs.
func (p *Pipeline) republishFindingsWithLayers() {
	p.mu.Lock()
	sec, rev := p.securityCands, p.reviewCands
	reg := p.reg
	layerByFile := p.layerByFile
	outDir := p.opts.OutDir
	p.mu.Unlock()
	if reg == nil {
		return
	}
	diag := func(msg string) { p.opts.progress(msg) }
	if sec != nil {
		if raw, err := json.Marshal(securityArtifact(mapSecurityCandidates(sec, reg, layerByFile, diag))); err == nil {
			_ = writeJSONFile(filepath.Join(outDir, "security-output.json"), raw)
		}
	}
	if rev != nil {
		if raw, err := json.Marshal(reviewArtifact(mapReviewCandidates(rev, reg, layerByFile, diag))); err == nil {
			_ = writeJSONFile(filepath.Join(outDir, "review-output.json"), raw)
		}
	}
}

// securityArtifact renders the public security shape (empty blast and
// diagrams: Go builds graph data from parsed repository evidence in a
// later change; the model never supplies graph data).
func securityArtifact(concerns []changestack.SecurityConcern) map[string]any {
	return map[string]any{
		"security": map[string]any{
			"concerns": concerns,
			"blast": map[string]any{
				"stats": []any{}, "nodes": []any{}, "edges": []any{},
			},
		},
		"diagrams": []any{},
	}
}

// reviewArtifact renders the public review shape.
func reviewArtifact(findings []changestack.Finding) map[string]any {
	return map[string]any{"findings": findings}
}

// runCorroboration executes a second-opinion pass when the configured mode
// asks for it. It shares the snapshot identity and prompt policy, never
// sees the primary candidates, and can never break the primary result: a
// timeout, failure, or invalid output only means "no corroboration".
func (p *Pipeline) runCorroboration(ctx context.Context, pass PassName, cfg SecondOpinionConfig, st stagedRun, primary []Candidate, trigger bool) []Candidate {
	mode := p.opts.SecondOpinion
	if mode == "" {
		mode = DefaultSecondOpinionMode
	}
	if mode == SecondOpinionOff {
		return nil
	}
	if mode != SecondOpinionAlways && !trigger {
		return nil
	}
	if cfg.Bin == "" || cfg.Model == "" {
		return nil
	}
	if _, err := harnessCaps(cfg.Bin); err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion unavailable: %v", pass, err))
		return nil
	}
	p.opts.progress(fmt.Sprintf("running %s second opinion (%s · %s)", pass, cfg.Bin, cfg.Model))
	runnerCfg := RunnerConfig{
		Bin: cfg.Bin, Model: cfg.Model, Reasoning: cfg.Reasoning,
		DiffPath: st.DiffPath, WorkspaceDir: st.InputsDir,
		ScratchDir: st.ScratchDir, RepoPath: p.opts.RepoPath,
		Timeout: p.opts.Timeout,
	}
	runner := p.execFor(pass, runnerCfg)
	prompt := renderPrompt(reviewPrompt, map[string]string{
		"__DIFF_PATH__":     st.DiffPath,
		"__MANIFEST_PATH__": filepath.Join(st.InputsDir, "manifest.json"),
	})
	if pass == PassSecuritySecond {
		prompt = renderPrompt(securityPrompt, map[string]string{
			"__DIFF_PATH__":     st.DiffPath,
			"__MANIFEST_PATH__": filepath.Join(st.InputsDir, "manifest.json"),
		})
	}
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion failed (primary findings stand): %v", pass, err))
		return nil
	}
	raw, err := extractJSON(out)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion produced no JSON (primary findings stand): %v", pass, err))
		return nil
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion produced invalid output (primary findings stand): %v", pass, err))
		return nil
	}
	keep, err := ValidateCandidatesForPass(strings.Split(string(pass), "-")[0], cands, p.reg)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion rejected (primary findings stand): %v", pass, err))
		return nil
	}
	return keep
}

// doSecurity runs the whole-diff security pass: v2 candidates are
// validated against the evidence registry, policy-filtered, optionally
// corroborated, and mapped into the public concern shape by Go.
func (p *Pipeline) doSecurity(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.opts.progress("security pass (AI agent)")
	securityJSON, err := p.execPass(ctx, PassSecurity, runner, renderPrompt(securityPrompt, map[string]string{
		"__DIFF_PATH__":     st.DiffPath,
		"__MANIFEST_PATH__": filepath.Join(st.InputsDir, "manifest.json"),
	}))
	if err != nil {
		return "", err
	}
	cands, err := DecodeCandidates(securityJSON)
	if err != nil {
		return "", p.failPass(PassSecurity, fmt.Errorf("security pass produced invalid output: %w", err))
	}
	p.mu.Lock()
	reg := p.reg
	p.mu.Unlock()
	kept, err := ValidateCandidatesForPass("security", cands, reg)
	if err != nil {
		return "", p.failPass(PassSecurity, fmt.Errorf("security pass produced invalid output: %w", err))
	}
	diag := func(msg string) { p.opts.progress(msg) }
	kept = applyPolicyFilters(kept, diag)
	second := p.runCorroboration(ctx, PassSecuritySecond, p.opts.SecuritySecond, st, kept, NeedsSecuritySecondOpinion(p.reviewCtx, kept))
	kept = reconcile(kept, second, reg, diag)
	p.mu.Lock()
	p.securityCands = kept
	layerByFile := p.layerByFile
	p.mu.Unlock()
	art, err := json.Marshal(securityArtifact(mapSecurityCandidates(kept, reg, layerByFile, diag)))
	if err != nil {
		return "", p.failPass(PassSecurity, err)
	}
	securityPath := filepath.Join(p.opts.OutDir, "security-output.json")
	if err := writeJSONFile(securityPath, art); err != nil {
		return "", p.failPass(PassSecurity, err)
	}
	p.finishPass(PassSecurity)
	p.setResult(Result{SecurityPath: securityPath})
	p.opts.progress("security written to " + securityPath)
	return securityPath, nil
}

// doReview runs the strict bug-hunting pass: v2 candidates are validated,
// policy-filtered, optionally corroborated, and mapped into the public
// finding shape by Go (evidence resolved to files and lines; deletion
// findings anchored to their insertion points). It reads only the staged
// diff and manifest — never the security pass's output.
func (p *Pipeline) doReview(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.opts.progress("review pass (AI agent)")
	reviewJSON, err := p.execPass(ctx, PassReview, runner, renderPrompt(reviewPrompt, map[string]string{
		"__DIFF_PATH__":     st.DiffPath,
		"__MANIFEST_PATH__": filepath.Join(st.InputsDir, "manifest.json"),
	}))
	if err != nil {
		return "", err
	}
	cands, err := DecodeCandidates(reviewJSON)
	if err != nil {
		return "", p.failPass(PassReview, fmt.Errorf("review pass produced invalid output: %w", err))
	}
	p.mu.Lock()
	reg := p.reg
	p.mu.Unlock()
	kept, err := ValidateCandidatesForPass("review", cands, reg)
	if err != nil {
		return "", p.failPass(PassReview, fmt.Errorf("review pass produced invalid output: %w", err))
	}
	diag := func(msg string) { p.opts.progress(msg) }
	kept = applyPolicyFilters(kept, diag)
	second := p.runCorroboration(ctx, PassReviewSecond, p.opts.ReviewSecond, st, kept, NeedsReviewSecondOpinion(p.reviewCtx, kept))
	kept = reconcile(kept, second, reg, diag)
	p.mu.Lock()
	p.reviewCands = kept
	layerByFile := p.layerByFile
	p.mu.Unlock()
	art, err := json.Marshal(reviewArtifact(mapReviewCandidates(kept, reg, layerByFile, diag)))
	if err != nil {
		return "", p.failPass(PassReview, err)
	}
	reviewPath := filepath.Join(p.opts.OutDir, "review-output.json")
	if err := writeJSONFile(reviewPath, art); err != nil {
		return "", p.failPass(PassReview, err)
	}
	p.finishPass(PassReview)
	p.setResult(Result{ReviewPath: reviewPath})
	p.opts.progress("review written to " + reviewPath)
	return reviewPath, nil
}

// doMerge combines the validated pass outputs into the merged
// findings-output.json the server consumes.
func (p *Pipeline) doMerge() error {
	res := p.getResult()
	securityRaw, err := os.ReadFile(res.SecurityPath)
	if err != nil {
		return fmt.Errorf("read security output: %w", err)
	}
	reviewRaw, err := os.ReadFile(res.ReviewPath)
	if err != nil {
		return fmt.Errorf("read review output: %w", err)
	}
	security, err := changestack.LoadSecurityJSONReader(string(securityRaw))
	if err != nil {
		return err
	}
	review, err := changestack.LoadReviewJSONReader(string(reviewRaw))
	if err != nil {
		return err
	}
	merged, err := marshalMerged(security, review)
	if err != nil {
		return err
	}
	findingsPath := filepath.Join(p.opts.OutDir, "findings-output.json")
	if err := writeJSONFile(findingsPath, merged); err != nil {
		return err
	}
	p.setResult(Result{FindingsPath: findingsPath})
	p.opts.progress("findings written to " + findingsPath)
	return nil
}

// execFor resolves the runner for a pass: the injected test fake wins,
// otherwise the configured subprocess adapter runs.
func (p *Pipeline) execFor(name PassName, cfg RunnerConfig) AgentRunner {
	if p.opts.Exec != nil {
		if fake, ok := p.opts.Exec[name]; ok && fake != nil {
			return fake
		}
	}
	return cfg
}

// stagedRun is the private per-run workspace handed to agent subprocesses:
// inputs/ holds the only review bytes the agent may read (diff, validated
// layers), scratch/ is the only place it may write. The whole tree is
// removed when the run finishes; agent-facing inputs never live in a broad
// temp directory, the home directory, or the repository.
type stagedRun struct {
	Dir        string
	InputsDir  string
	ScratchDir string
	DiffPath   string
}

func (s stagedRun) remove() { os.RemoveAll(s.Dir) }

// stageInputsFromRaw stages already-rendered diff bytes into a private
// 0700 run directory: the diff, the derived trusted manifest, and nothing
// else. Deterministic — the same bytes always produce the same manifest.
func (p *Pipeline) stageInputsFromRaw(raw string) (stagedRun, *ReviewContext, DiffManifest, error) {
	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		return stagedRun{}, nil, DiffManifest{}, err
	}
	diffPath, err := stageFile(inputs, "review.diff", []byte(raw))
	if err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, err
	}
	reviewCtx := BuildReviewContext(raw, DefaultContextBudget)
	if _, err := stageFile(inputs, "manifest.json", reviewCtx.JSON()); err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, err
	}
	manifest, err := BuildManifest(raw)
	if err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, fmt.Errorf("build manifest: %w", err)
	}
	return stagedRun{Dir: runDir, InputsDir: inputs, ScratchDir: scratch, DiffPath: diffPath}, reviewCtx, manifest, nil
}

// stageInputs renders the review diff from the configured scope and
// stages it.
func (p *Pipeline) stageInputs(ctx context.Context) (string, stagedRun, *ReviewContext, DiffManifest, error) {
	raw, err := p.opts.renderDiff(ctx)
	if err != nil {
		return "", stagedRun{}, nil, DiffManifest{}, err
	}
	st, reviewCtx, manifest, err := p.stageInputsFromRaw(raw)
	return raw, st, reviewCtx, manifest, err
}

// stageLayersFile copies the validated layers artifact into the staged
// inputs so downstream passes read it from the private run directory
// rather than the shared output directory.
func stageLayersFile(st stagedRun, layersJSON []byte) (string, error) {
	return stageFile(st.InputsDir, "layers.json", layersJSON)
}

// execPass marks the pass running, invokes the agent, and records a failure
// on error. On success the caller validates and finishes the pass.
func (p *Pipeline) execPass(ctx context.Context, name PassName, runner AgentRunner, prompt string) ([]byte, error) {
	p.mu.Lock()
	for i := range p.passes {
		if p.passes[i].Name == name {
			p.passes[i].Status = PassRunning
			p.passes[i].Attempt++
			p.passes[i].StartedAt = time.Now().UTC()
			p.passes[i].FinishedAt = time.Time{}
			p.passes[i].DurationMs = 0
			p.passes[i].Error = ""
			break
		}
	}
	p.mu.Unlock()
	p.persist()

	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return nil, p.failPass(name, fmt.Errorf("%s pass: %w", name, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return nil, p.failPass(name, fmt.Errorf("%s pass: %w", name, err))
	}
	return raw, nil
}

// finishPass marks a pass done with its elapsed time.
func (p *Pipeline) finishPass(name PassName) {
	p.mu.Lock()
	var snap PassState
	for i := range p.passes {
		if p.passes[i].Name == name {
			now := time.Now().UTC()
			p.passes[i].Status = PassDone
			p.passes[i].FinishedAt = now
			p.passes[i].DurationMs = now.Sub(p.passes[i].StartedAt).Milliseconds()
			snap = p.passes[i]
			break
		}
	}
	onPass := p.opts.OnPass
	p.mu.Unlock()
	p.persist()
	if onPass != nil {
		onPass(snap)
	}
}

// failPass records the failure and returns it for the caller to propagate.
func (p *Pipeline) failPass(name PassName, err error) error {
	p.mu.Lock()
	var snap PassState
	for i := range p.passes {
		if p.passes[i].Name == name {
			now := time.Now().UTC()
			p.passes[i].Status = PassFailed
			p.passes[i].FinishedAt = now
			if !p.passes[i].StartedAt.IsZero() {
				p.passes[i].DurationMs = now.Sub(p.passes[i].StartedAt).Milliseconds()
			}
			p.passes[i].Error = err.Error()
			snap = p.passes[i]
			break
		}
	}
	p.runErr = err
	onPass := p.opts.OnPass
	p.mu.Unlock()
	p.persist()
	if onPass != nil {
		onPass(snap)
	}
	return err
}

func (p *Pipeline) setResult(r Result) {
	p.mu.Lock()
	if r.LayersPath != "" {
		p.result.LayersPath = r.LayersPath
	}
	if r.SecurityPath != "" {
		p.result.SecurityPath = r.SecurityPath
	}
	if r.ReviewPath != "" {
		p.result.ReviewPath = r.ReviewPath
	}
	if r.FindingsPath != "" {
		p.result.FindingsPath = r.FindingsPath
	}
	p.mu.Unlock()
	p.persist()
}

// getResult returns the accumulated artifact paths.
func (p *Pipeline) getResult() Result {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.result
}

func (p *Pipeline) markDone() {
	p.mu.Lock()
	p.done = true
	p.runErr = nil
	p.mu.Unlock()
	p.persist()
}

func (p *Pipeline) outcome() Outcome {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outcomeLocked()
}

func (p *Pipeline) outcomeLocked() Outcome {
	out := make([]PassState, len(p.passes))
	copy(out, p.passes)
	return Outcome{Result: p.result, Passes: out}
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// marshalMerged renders the merged server findings from the validated pass
// outputs.
func marshalMerged(security *changestack.SecurityOutput, review *changestack.ReviewOutput) ([]byte, error) {
	merged := changestack.MergeFindings(security, review)
	raw, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("merge findings: %w", err)
	}
	return raw, nil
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
