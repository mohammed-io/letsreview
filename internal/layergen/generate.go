package layergen

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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

//go:embed prompts/describe.txt
var describePrompt string

//go:embed prompts/diagrams.txt
var diagramsPrompt string

//go:embed prompts/review-policy.txt
var reviewPolicy string

// renderPrompt prepends the shared review security policy to a pass prompt
// exactly once and substitutes the pass's placeholder values. Every pass
// renders through this function so the policy can never drift out of a
// prompt, and placeholders left over from an editing mistake fail loudly
// in the rendered text instead of silently reaching the model.
func renderPrompt(tmpl string, vals map[string]string, readFiles ...string) string {
	body := tmpl
	for k, v := range vals {
		body = strings.ReplaceAll(body, k, v)
	}
	exceptions := "- None. All inputs are inline; no file reads are permitted."
	if len(readFiles) > 0 {
		files := append([]string(nil), readFiles...)
		sort.Strings(files)
		exceptions = "- " + strings.Join(files, "\n- ")
	}
	policy := strings.ReplaceAll(reviewPolicy, "__READ_FILE_EXCEPTIONS__", exceptions)
	return policy + "\n" + body
}

// Result carries the written artifact paths. FindingsPath is the merged
// security+review output the server consumes via --findings-json; the
// per-pass SecurityPath and ReviewPath keep the individual shapes. OutDir
// and RunID stamp provenance so the server can persist the artifacts into
// the store with their run row (QALAMIO-54) without re-deriving either.
type Result struct {
	LayersPath   string
	SecurityPath string
	ReviewPath   string
	FindingsPath string
	OutDir       string
	RunID        string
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
	// Reasoning is the shared reasoning-effort default for every pass
	// (else REASONING env). Validated per harness (agy: --effort,
	// codex: -c model_reasoning_effort); empty means harness default.
	Reasoning string
	// LayersBin / LayersModel override the fast grouping pass
	// (else LAYERS_BIN / LAYERS_MODEL env).
	LayersBin   string
	LayersModel string
	// DescribeBin / DescribeModel override the summaries pass
	// (else DESCRIBE_BIN / DESCRIBE_MODEL env). It reads code content like
	// the analysis passes, so it defaults to the shared harness, not the
	// fast grouping tier.
	DescribeBin   string
	DescribeModel string
	// DiagramsBin / DiagramsModel override the diagrams pass (else
	// DIAGRAMS_BIN / DIAGRAMS_MODEL env). QALAMIO-55: diagrams are their
	// own agent run in the parallel tier; they default to the same tier
	// as describe (shared harness + model).
	DiagramsBin   string
	DiagramsModel string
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
	// OnPassLog observes the raw agent stdout of every harness invocation
	// within a pass — primary runs, retries (attempt N), and corroborating
	// second opinions alike. Chunks arrive per invocation and are meant to
	// be appended by the caller (CI-style pass logs). The prompt is not
	// included; output and harness errors are.
	OnPassLog func(pass PassName, chunk string)
	// OnPassInputs observes every harness invocation's full inputs — the
	// rendered prompt, the resolved command line, and the staged payload
	// files — fired at invocation START (QALAMIO-65), so inputs are
	// queryable while the pass still runs. It must not block.
	OnPassInputs func(pass PassName, inv PassInvocation)
	// Exec overrides the subprocess adapter per pass. Tests use it to
	// inject fake runners; when nil the RunnerConfig subprocess runs.
	Exec map[PassName]AgentRunner
}

func (o Options) progress(msg string) {
	if o.Progress != nil {
		o.Progress(msg)
	}
}

// emitCoverage reports one pass's input coverage on the progress channel
// and in the pass log: how many changed files the model actually saw
// content for versus how many the context budget elided. An empty result
// can then never read as a clean bill of health — the log names exactly
// what was not shown (QALAMIO-62).
func (p *Pipeline) emitCoverage(pass PassName, withContent, elided int) {
	msg := fmt.Sprintf("%s coverage: %d %s with content, %d elided", pass, withContent, pluralFiles(withContent), elided)
	p.opts.progress(msg)
	if hook := p.opts.OnPassLog; hook != nil {
		hook(pass, msg+"\n")
	}
}

func pluralFiles(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

// reviewContextCoverage splits the trusted manifest by the coverage the
// bounded model-facing diff recorded: files whose hunks were shown (full
// or partial) versus files whose section the budget elided entirely.
func reviewContextCoverage(rc *ReviewContext) (withContent, elided int) {
	if rc == nil {
		return 0, 0
	}
	for i := range rc.Files {
		switch rc.Files[i].ContentCoverage {
		case "full", "partial":
			withContent++
		default:
			elided++
		}
	}
	return withContent, elided
}

// layerContextCoverage splits the layers-with-content handoff by its
// elided flags: files whose diff section reached the prompt versus files
// the context budget dropped (or binary sections).
func layerContextCoverage(doc LayerContextDoc) (withContent, elided int) {
	for _, l := range doc.Layers {
		for _, f := range l.Files {
			if f.Elided {
				elided++
			} else {
				withContent++
			}
		}
	}
	return withContent, elided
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
		reasoning := o.Reasoning
		if reasoning == "" {
			reasoning = os.Getenv("REASONING")
		}
		return RunnerConfig{
			Bin:       PickBin(bin, o.Bin, passBinEnv, "LAYER_BIN", fallbackBin),
			Model:     PickModel(model, o.Model, passModelEnv, "LAYER_MODEL", fallbackModel),
			Reasoning: reasoning,
			DiffPath:  diffPath,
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
		PassDescribe: mk(o.DescribeBin, o.DescribeModel, "DESCRIBE_BIN", "DESCRIBE_MODEL", DefaultBin, DefaultModel),
		PassSecurity: mk(o.SecurityBin, o.SecurityModel, "SECURITY_BIN", "SECURITY_MODEL", DefaultBin, DefaultModel),
		PassReview:   mk(o.ReviewBin, o.ReviewModel, "REVIEW_BIN", "REVIEW_MODEL", DefaultBin, DefaultModel),
		PassDiagrams: mk(o.DiagramsBin, o.DiagramsModel, "DIAGRAMS_BIN", "DIAGRAMS_MODEL", DefaultBin, DefaultModel),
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
		caps, err := harnessCaps(r.Bin)
		if err != nil {
			return err
		}
		if !caps.SupportsReasoning(r.Reasoning) {
			return fmt.Errorf("harness %s does not support reasoning %q", caps.Name, r.Reasoning)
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

// ErrEmptyDiff reports a review scope with no differences. Callers treat it
// as "nothing to review" and skip the pipeline instead of failing it — no
// pass ever starts, no state is persisted, no agent is launched.
var ErrEmptyDiff = errors.New("no differences to review")

// renderDiff returns the review diff text, either from --diff-file or from
// git exactly as the server would see it.
func (o Options) renderDiff(ctx context.Context) (string, error) {
	if o.DiffFile != "" {
		raw, err := os.ReadFile(o.DiffFile)
		if err != nil {
			return "", fmt.Errorf("read diff file: %w", err)
		}
		if strings.TrimSpace(string(raw)) == "" {
			return "", fmt.Errorf("no differences found in %s: %w", o.DiffFile, ErrEmptyDiff)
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
		return "", fmt.Errorf("no differences found for this review scope: %w", ErrEmptyDiff)
	}
	return raw, nil
}

// EmptyScope renders the review diff for opts and reports whether it holds
// nothing to review (empty after trimming whitespace). It stages nothing
// and launches nothing — a cheap pre-check before starting a pipeline.
func (o Options) EmptyScope(ctx context.Context) (bool, error) {
	if _, err := o.renderDiff(ctx); err != nil {
		if errors.Is(err, ErrEmptyDiff) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// Generate runs five review passes — lean layering, then summaries,
// diagrams, security analysis, and strict code review concurrently — and
// writes layers-output.json, security-output.json, review-output.json plus
// the merged findings-output.json the server consumes via --findings-json.
// It returns the per-pass states with timings alongside the artifact paths.
func Generate(ctx context.Context, opts Options) (Outcome, error) {
	return NewPipeline(opts).Run(ctx)
}

// Run executes the pipeline to completion, driving each pass through
// pending → running → done|failed and recording harness, model, and timing
// per pass. Layering runs first; describe, security and review follow
// concurrently once grouping lands. A failure stops the pipeline (Retry
// resumes from the failed pass).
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
		RunID:         newRunID(),
		DiffHash:      HashDiff(raw),
		PolicyHash:    policyHash(),
		BaseRef:       p.opts.BaseRef,
		CreatedAt:     time.Now().UTC(),
		DocumentsHash: HashDiff(string(st.DocumentsJSON)),
	}
	_ = persistSnapshot(p.opts.OutDir, snap, st.InputsDir, []byte(raw))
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

	// Layering runs first, alone: describe, security and review findings
	// map onto layers (and the blast graph needs layer nodes), so they
	// wait for grouping to land. A layer failure stops the run before any
	// analysis burns calls against an ungrouped diff.
	p.opts.progress("running layering pass (AI agent)")
	if _, err := p.doLayers(ctx, p.execFor(PassLayers, runners[PassLayers]), st); err != nil {
		return p.outcome(), err
	}
	// Describe, security, review and diagrams run concurrently with each
	// other once layers exist.
	p.opts.progress("running describe, security, review and diagrams passes (AI agents)")
	var wg sync.WaitGroup
	errs := make([]error, 4)
	wg.Add(4)
	go func() {
		defer wg.Done()
		if _, err := p.doDescribe(ctx, p.execFor(PassDescribe, runners[PassDescribe]), st); err != nil {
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
	go func() {
		defer wg.Done()
		// Diagrams enhance — their failure never fails the run; the
		// pass row keeps the error and its retry affordance.
		p.doDiagrams(ctx, p.execFor(PassDiagrams, runners[PassDiagrams]), st)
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
	res := p.result
	p.mu.Unlock()

	// Upstream artifact required by the tail must exist; otherwise fall
	// back to a full run.
	if start >= 1 && !fileExists(res.LayersPath) {
		return p.Run(ctx)
	}

	if err := p.opts.validateRunners(); err != nil {
		return p.retryBlocked(err)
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
		return p.retryBlocked(err)
	}
	st, reviewCtx, manifest, err := p.stageInputsFromRaw(string(rawBytes), snap)
	if err != nil {
		return p.retryBlocked(err)
	}
	defer st.remove()
	p.mu.Lock()
	p.diffHash = snap.DiffHash
	p.snapshot = snap
	p.reviewCtx = reviewCtx
	p.manifest = manifest
	p.reg = buildEvidenceRegistry(reviewCtx)
	p.mu.Unlock()

	// The retry is committed: only now reset the tail passes so the state
	// machine reflects the re-run about to start. Every early check above
	// runs BEFORE this reset — a retry that cannot launch (corrupt
	// snapshot, staging failure, invalid runners) must leave the previous
	// terminal state visible, never strand the passes in a dead "pending"
	// with no error and no retry action.
	p.mu.Lock()
	for i := start; i < len(p.passes); i++ {
		p.passes[i].Status = PassPending
		p.passes[i].Error = ""
	}
	p.done = false
	p.runErr = nil
	p.mu.Unlock()
	p.persist()

	runners := p.opts.runners(st.DiffPath, st.ScratchDir)
	// Layering first, alone (same order as a fresh run): the parallel
	// tier waits for grouping. When the retry keeps upstream layers,
	// re-adopt them instead of re-asking the model.
	if start == 0 {
		p.opts.progress("running layering pass (AI agent)")
		if _, err := p.doLayers(ctx, p.execFor(PassLayers, runners[PassLayers]), st); err != nil {
			return p.outcome(), err
		}
	} else {
		rawLayers, err := os.ReadFile(res.LayersPath)
		if err != nil {
			return p.outcome(), fmt.Errorf("read layers output for staging: %w", err)
		}
		if _, err := stageLayersFile(st, rawLayers); err != nil {
			return p.outcome(), err
		}
		if err := p.restoreLayers(st); err != nil {
			return p.outcome(), err
		}
	}
	p.opts.progress("running describe, security and review passes (AI agents)")
	var wg sync.WaitGroup
	errs := make([]error, 3)
	wg.Add(3)
	go func() {
		defer wg.Done()
		if start > 1 {
			return
		}
		if _, err := p.doDescribe(ctx, p.execFor(PassDescribe, runners[PassDescribe]), st); err != nil {
			errs[0] = err
		}
	}()
	go func() {
		defer wg.Done()
		if start > 2 {
			return
		}
		if _, err := p.doSecurity(ctx, p.execFor(PassSecurity, runners[PassSecurity]), st); err != nil {
			errs[1] = err
		}
	}()
	go func() {
		defer wg.Done()
		if start > 3 {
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

// ErrPassRunning reports a lone-pass retry that cannot launch because the
// target pass itself is already running. Siblings running is fine — only
// the target is exclusive.
var ErrPassRunning = errors.New("pass is already running")

// RetryPass re-runs exactly one pass against the run's immutable snapshot,
// even while sibling passes are still running. Only the target pass is
// reset; siblings keep their states, attempts, and errors. The retry gets
// its own staged workspace (own scratch dir), so it never shares agent
// writable state with in-flight siblings; live grouping, manifest, and
// evidence stay untouched because the bytes are identical. Security,
// review, and describe re-merge findings afterwards so the UI picks up the
// new artifact; layers republishes downstream layer ids the same way.
func (p *Pipeline) RetryPass(ctx context.Context, name PassName) (Outcome, error) {
	p.mu.Lock()
	idx := -1
	for i, s := range p.passes {
		if s.Name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		p.mu.Unlock()
		return p.outcomeLocked(), fmt.Errorf("unknown pass %q", name)
	}
	if p.passes[idx].Status == PassRunning {
		p.mu.Unlock()
		return p.outcomeLocked(), fmt.Errorf("retry %s: %w", name, ErrPassRunning)
	}
	res := p.result
	snap := p.snapshot
	p.mu.Unlock()

	if err := p.opts.validateRunners(); err != nil {
		return p.retryBlocked(err)
	}

	// Same immutable snapshot as a full retry: persisted bytes, verified,
	// never a fresh render of a changed working tree. Without one there
	// is nothing to re-run against — starting from scratch is the
	// Generate path, not a retry.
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
		return p.outcome(), fmt.Errorf("no completed snapshot to retry %s against", name)
	}
	rawBytes, err := os.ReadFile(filepath.Join(runsRoot(p.opts.OutDir), snap.RunID, "review.diff"))
	if err != nil {
		return p.outcome(), fmt.Errorf("no completed snapshot to retry %s against", name)
	}
	if err := verifySnapshotBytes(snap, rawBytes); err != nil {
		return p.retryBlocked(err)
	}
	st, _, _, err := p.stageInputsFromRaw(string(rawBytes), snap)
	if err != nil {
		return p.retryBlocked(err)
	}
	defer st.remove()

	// The retry is committed: reset ONLY the target pass. A full Retry
	// that started it meanwhile is detected here, not after burning an
	// agent call.
	p.mu.Lock()
	if p.passes[idx].Status == PassRunning {
		p.mu.Unlock()
		return p.outcomeLocked(), fmt.Errorf("retry %s: %w", name, ErrPassRunning)
	}
	// Upstream layers must exist for every pass but layers itself.
	if name != PassLayers && !fileExists(res.LayersPath) {
		p.mu.Unlock()
		return p.outcome(), fmt.Errorf("retry %s needs layers output: %w", name, errNoLayersForRetry)
	}
	p.passes[idx].Status = PassPending
	p.passes[idx].Error = ""
	p.done = false
	p.mu.Unlock()
	p.persist()

	// Describe, security, and review read the staged layers copy; layers
	// writes it. Stage the current artifact into this retry's workspace
	// so concurrent siblings never share stage files.
	if name != PassLayers {
		rawLayers, err := os.ReadFile(res.LayersPath)
		if err != nil {
			return p.outcome(), fmt.Errorf("read layers output for staging: %w", err)
		}
		if _, err := stageLayersFile(st, rawLayers); err != nil {
			return p.outcome(), err
		}
		if err := p.stageLayerContext(st, rawLayers); err != nil {
			return p.outcome(), err
		}
	}

	runners := p.opts.runners(st.DiffPath, st.ScratchDir)
	var runErr error
	switch name {
	case PassLayers:
		p.opts.progress("running layering pass (AI agent)")
		_, runErr = p.doLayers(ctx, p.execFor(PassLayers, runners[PassLayers]), st)
	case PassDescribe:
		p.opts.progress("running describe pass (AI agent)")
		_, runErr = p.doDescribe(ctx, p.execFor(PassDescribe, runners[PassDescribe]), st)
	case PassSecurity:
		p.opts.progress("running security pass (AI agent)")
		_, runErr = p.doSecurity(ctx, p.execFor(PassSecurity, runners[PassSecurity]), st)
	case PassReview:
		p.opts.progress("running review pass (AI agent)")
		_, runErr = p.doReview(ctx, p.execFor(PassReview, runners[PassReview]), st)
	case PassDiagrams:
		p.opts.progress("running diagrams pass (AI agent)")
		p.doDiagrams(ctx, p.execFor(PassDiagrams, runners[PassDiagrams]), st)
	default:
		return p.outcome(), fmt.Errorf("unknown pass %q", name)
	}
	if runErr != nil {
		return p.outcome(), runErr
	}
	// Re-merge available successful outputs so findings-output.json
	// reflects the new artifact. A concurrent sibling finishing at the
	// same moment merges too — doMerge serializes snapshot reads through
	// publication, and the file replacement is atomic.
	res = p.getResult()
	if res.SecurityPath != "" || res.ReviewPath != "" || len(p.getLayerDiagrams()) > 0 {
		if merr := p.doMerge(); merr != nil {
			return p.outcome(), merr
		}
	}
	return p.outcome(), nil
}

var errNoLayersForRetry = errors.New("layers artifact missing")

// retryBlocked reports a retry that failed before any pass could start. The
// per-pass states were not reset yet, so the previous terminal state keeps
// its error text and Retry action in the UI; the CLI log gets the reason.
func (p *Pipeline) retryBlocked(err error) (Outcome, error) {
	p.opts.progress(fmt.Sprintf("retry blocked before any pass could run: %v", err))
	return p.outcome(), err
}

// fileIndexJSON renders the compact per-file identity index the layering
// pass groups from: ids, paths, statuses, counts — nothing else.
func fileIndexJSON(files []ManifestFile) []byte {
	var b bytes.Buffer
	b.WriteString("[")
	for i, mf := range files {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":%q,"path":%q,"status":%q,"added":%d,"deleted":%d}`,
			mf.ID, mf.Path, mf.Status, mf.Added, mf.Deleted)
	}
	b.WriteString("]")
	return b.Bytes()
}

// doLayers runs the lean grouping pass over the whole diff in a single
// model call, validates the grouping against the manifest (one membership
// per file, no invented IDs, nothing omitted), and hydrates the public
// layers artifact with every deterministic field — counts, statuses,
// totals, and layer IDs come from Go, never the model. The response is
// ids-only by design (see layering.txt): prose — hunk summaries,
// one-liners, the overview summary, diagrams — is the describe pass's job,
// so this call stays small and fast on branch-wide diffs. Invalid grouping
// fails the pass; there is no repair call. It writes layers-output.json,
// stages a copy into the run's private inputs, and returns the staged
// layers path.
func (p *Pipeline) doLayers(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.startPass(PassLayers)
	p.opts.progress(fmt.Sprintf("layering %d files (single pass)", len(p.manifest.Files)))
	// Bulky payloads ride staged @-references on agy (see bootstrap.go):
	// the agent may read only its index file under the injected policy.
	// Commands, other tools, and repository searches remain prohibited.
	indexVal, err := p.promptPayload(PassLayers, runner, st, "layering-index.json", fileIndexJSON(p.manifest.Files))
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("stage layering index: %w", err))
	}
	prompt := renderRunPrompt(runner, st, layeringPrompt, map[string]string{
		"__FILE_INDEX__": indexVal,
	}, promptReadFiles(runner, indexVal)...)
	prompt = withFileRefNotice(runner, prompt)
	out, err := runner.Run(ctx, prompt)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("%s pass: %w", PassLayers, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("%s pass: %w", PassLayers, err))
	}
	grouping, err := DecodeGrouping(raw)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("layering pass produced invalid grouping output: %w", err))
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
	hydrated, err := HydrateLayersJSON(p.manifest, grouping)
	if err != nil {
		return "", p.failPass(PassLayers, err)
	}
	layersBytes, err := json.Marshal(hydrated)
	if err != nil {
		return "", p.failPass(PassLayers, fmt.Errorf("render layers output: %w", err))
	}
	layersPath := filepath.Join(p.runArtifactDir(), "layers-output.json")
	if err := writeJSONFile(layersPath, layersBytes); err != nil {
		return "", p.failPass(PassLayers, err)
	}
	if _, err := stageLayersFile(st, layersBytes); err != nil {
		return "", p.failPass(PassLayers, err)
	}
	if err := p.stageLayerContext(st, layersBytes); err != nil {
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
	p.opts.progress("layers written")
	return layersPath, nil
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

// doDescribe runs the prose pass over the validated grouping: per-hunk
// change summaries with attention severities, per-file one-liners, and the
// run's two-sentence overview summary. It merges
// everything into layers-output.json (grouping untouched) and restages it.
// Unknown file ids fail the pass; unusable summaries drop with a note.
func (p *Pipeline) doDescribe(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.startPass(PassDescribe)
	p.opts.progress(fmt.Sprintf("describing %d files (AI agent)", len(p.manifest.Files)))
	bounded, err := os.ReadFile(st.DiffPath)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("read staged diff: %w", err))
	}
	stagedLayers, err := stagedLayersPath(st)
	if err != nil {
		return "", p.failPass(PassDescribe, err)
	}
	layersRaw, err := os.ReadFile(stagedLayers)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("read staged layers: %w", err))
	}
	hydrated, err := changestack.LoadLayersJSONReader(string(layersRaw))
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("staged layers invalid: %w", err))
	}
	descJSON, describeWith, describeElided := describeContextJSON(string(bounded), p.manifest, hydrated)
	payload, err := p.promptPayload(PassDescribe, runner, st, "describe-context.json", descJSON)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("stage describe context: %w", err))
	}
	prompt := withFileRefNotice(runner, renderRunPrompt(runner, st, describePrompt, map[string]string{
		"__DESCRIBE_CONTEXT__": payload,
	}, promptReadFiles(runner, payload)...))
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassDescribe, describeWith, describeElided)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("%s pass: %w", PassDescribe, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("%s pass: %w", PassDescribe, err))
	}
	described, err := DecodeDescribe(raw)
	if err != nil {
		return "", p.failPass(PassDescribe, fmt.Errorf("describe pass produced invalid output: %w", err))
	}
	// Supplementary summaries are sanitized, not strictly validated:
	// unusable entries drop with a note while unknown ids fail the pass.
	files := make([]GroupingFile, 0, len(described.Files))
	for _, f := range described.Files {
		files = append(files, GroupingFile{ID: f.ID, Summary: f.Summary, Summaries: f.Summaries})
	}
	if err := sanitizeFileSummaries(p.manifest, files, string(PassDescribe), p.opts.progress); err != nil {
		return "", p.failPass(PassDescribe, err)
	}
	merged, err := ApplyDescribeOutput(layersRaw, p.manifest, DescribeOutput{Files: describeFiles(files), Summary: described.Summary}, p.opts.progress)
	if err != nil {
		return "", p.failPass(PassDescribe, err)
	}
	layersPath := filepath.Join(p.runArtifactDir(), "layers-output.json")
	if err := writeJSONFile(layersPath, merged); err != nil {
		return "", p.failPass(PassDescribe, err)
	}
	if _, err := stageLayersFile(st, merged); err != nil {
		return "", p.failPass(PassDescribe, err)
	}
	p.setResult(Result{LayersPath: layersPath})
	p.finishPass(PassDescribe)
	p.opts.progress("summaries written")
	return layersPath, nil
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

// doDiagrams runs the diagrams pass over the validated grouping: one
// model call with per-layer diff slices (QALAMIO-55 — its own pass, so a
// slow describe no longer blocks diagrams and retry/log granularity is
// independent). Diagrams enhance: any failure soft-fails the pass row
// (kept visible with its retry affordance) and leaves the run healthy;
// the merge proceeds with whatever diagrams exist.
func (p *Pipeline) doDiagrams(ctx context.Context, runner AgentRunner, st stagedRun) {
	p.startPass(PassDiagrams)
	p.opts.progress("drawing sequence diagrams (AI agent)")
	doc, err := loadStagedLayerContext(st)
	if err != nil {
		p.failPassSoft(PassDiagrams, err)
		return
	}
	validIDs := make(map[int]bool, len(doc.Layers))
	for _, l := range doc.Layers {
		validIDs[l.ID] = true
	}
	diagramsWith, diagramsElided := layerContextCoverage(doc)
	docRaw, err := json.Marshal(doc)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("render layer context: %w", err))
		return
	}
	layersVal, err := p.promptPayload(PassDiagrams, runner, st, "diagrams-layers.json", docRaw)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("cannot stage layer context: %w", err))
		return
	}
	prompt := withFileRefNotice(runner, renderRunPrompt(runner, st, diagramsPrompt, map[string]string{
		"__LAYERS_JSON__": layersVal,
	}, promptReadFiles(runner, layersVal)...))
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassDiagrams, diagramsWith, diagramsElided)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass: %w", PassDiagrams, err))
		return
	}
	raw, err := extractJSON(out)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass: %w", PassDiagrams, err))
		return
	}
	diags, err := DecodeDiagrams(raw, validIDs)
	if err != nil {
		p.failPassSoft(PassDiagrams, fmt.Errorf("%s pass produced invalid output: %w", PassDiagrams, err))
		return
	}
	p.mu.Lock()
	p.layerDiagrams = diags
	p.mu.Unlock()
	p.finishPass(PassDiagrams)
	p.opts.progress(fmt.Sprintf("diagrams drawn for %d layers", len(diags)))
}

// getLayerDiagrams returns the stashed layer diagrams for the merge.
func (p *Pipeline) getLayerDiagrams() []changestack.LayerDiagramsIn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.layerDiagrams
}

// restoreLayers re-adopts a persisted layers artifact on a retry that
// keeps upstream work: grouping facts are re-derived from the artifact
// instead of re-asking the model, and the layers-with-content handoff is
// restaged for the downstream passes.
func (p *Pipeline) restoreLayers(st stagedRun) error {
	raw, err := os.ReadFile(filepath.Join(st.InputsDir, "layers.json"))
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
	if err := p.stageLayerContext(st, raw); err != nil {
		return err
	}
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
	p.mu.Unlock()
	if reg == nil {
		return
	}
	diag := func(msg string) { p.opts.progress(msg) }
	if sec != nil {
		if raw, err := json.Marshal(securityArtifact(mapSecurityCandidates(sec, reg, layerByFile, diag))); err == nil {
			_ = writeJSONFile(filepath.Join(p.runArtifactDir(), "security-output.json"), raw)
		}
	}
	if rev != nil {
		if raw, err := json.Marshal(reviewArtifact(mapReviewCandidates(rev, reg, layerByFile, diag))); err == nil {
			_ = writeJSONFile(filepath.Join(p.runArtifactDir(), "review-output.json"), raw)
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

// analysisPrompt stages only this invocation's diff, evidence, and layer
// legend, then grants file reads for those host-generated references.
func (p *Pipeline) analysisPrompt(runner AgentRunner, st stagedRun, pass PassName, tmpl string) (string, error) {
	legend, err := p.stageLayersLegend(runner, st, pass)
	if err != nil {
		return "", err
	}
	diff, err := p.promptPayload(pass, runner, st, string(pass)+".diff", []byte(st.DiffText))
	if err != nil {
		return "", fmt.Errorf("stage %s diff: %w", pass, err)
	}
	evidence, err := p.promptPayload(pass, runner, st, string(pass)+".evidence.md", []byte(evidenceTable(p.reviewCtx.Files)))
	if err != nil {
		return "", fmt.Errorf("stage %s evidence: %w", pass, err)
	}
	prompt := renderRunPrompt(runner, st, tmpl, map[string]string{
		"__DIFF_CONTENT__": diff, "__EVIDENCE_TABLE__": evidence, "__LAYERS_CONTEXT__": legend,
	}, promptReadFiles(runner, diff, evidence, legend)...)
	return withFileRefNotice(runner, prompt), nil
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
	tmpl := reviewPrompt
	if pass == PassSecuritySecond {
		tmpl = securityPrompt
	}
	prompt, err := p.analysisPrompt(runner, st, pass, tmpl)
	if err != nil {
		p.opts.progress(fmt.Sprintf("%s second opinion input staging failed (primary findings stand): %v", pass, err))
		return nil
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

// doSecurity runs the diff security pass in one invocation over the whole
// bounded diff: candidates are validated against the global evidence
// registry, then policy-filtered, optionally corroborated, and mapped into
// the public concern shape by Go.
func (p *Pipeline) doSecurity(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.opts.progress("security pass (AI agent)")
	p.startPass(PassSecurity)
	prompt, err := p.analysisPrompt(runner, st, PassSecurity, securityPrompt)
	if err != nil {
		return "", p.failPass(PassSecurity, err)
	}
	securityWith, securityElided := reviewContextCoverage(p.reviewCtx)
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassSecurity, securityWith, securityElided)
	if err != nil {
		return "", p.failPass(PassSecurity, fmt.Errorf("%s pass: %w", PassSecurity, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return "", p.failPass(PassSecurity, fmt.Errorf("%s pass: %w", PassSecurity, err))
	}
	cands, err := DecodeCandidates(raw)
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
	securityPath := filepath.Join(p.runArtifactDir(), "security-output.json")
	if err := writeJSONFile(securityPath, art); err != nil {
		return "", p.failPass(PassSecurity, err)
	}
	p.finishPass(PassSecurity)
	p.setResult(Result{SecurityPath: securityPath})
	p.opts.progress("security written")
	return securityPath, nil
}

// doReview runs the strict bug-hunting pass: v2 candidates are validated,
// policy-filtered, optionally corroborated, and mapped into the public
// finding shape by Go (evidence resolved to files and lines; deletion
// findings anchored to their insertion points). It reads only the staged
// diff and manifest — never the security pass's output.
func (p *Pipeline) doReview(ctx context.Context, runner AgentRunner, st stagedRun) (string, error) {
	p.opts.progress("review pass (AI agent)")
	p.startPass(PassReview)
	prompt, err := p.analysisPrompt(runner, st, PassReview, reviewPrompt)
	if err != nil {
		return "", p.failPass(PassReview, err)
	}
	reviewWith, reviewElided := reviewContextCoverage(p.reviewCtx)
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassReview, reviewWith, reviewElided)
	if err != nil {
		return "", p.failPass(PassReview, fmt.Errorf("%s pass: %w", PassReview, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return "", p.failPass(PassReview, fmt.Errorf("%s pass: %w", PassReview, err))
	}
	cands, err := DecodeCandidates(raw)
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
	reviewPath := filepath.Join(p.runArtifactDir(), "review-output.json")
	if err := writeJSONFile(reviewPath, art); err != nil {
		return "", p.failPass(PassReview, err)
	}
	p.finishPass(PassReview)
	p.setResult(Result{ReviewPath: reviewPath})
	p.opts.progress("review written")
	return reviewPath, nil
}

// doMerge combines the validated pass outputs into the merged
// findings-output.json the server consumes.
func (p *Pipeline) doMerge() error {
	p.mergeMu.Lock()
	defer p.mergeMu.Unlock()
	res := p.getResult()
	var security *changestack.SecurityOutput
	var review *changestack.ReviewOutput
	// A failed pass may have no artifact. Publish successful siblings;
	// Run still returns the pass error and keeps its failed state visible.
	if res.SecurityPath != "" {
		raw, err := os.ReadFile(res.SecurityPath)
		if err != nil {
			return fmt.Errorf("read security output: %w", err)
		}
		security, err = changestack.LoadSecurityJSONReader(string(raw))
		if err != nil {
			return err
		}
	}
	if res.ReviewPath != "" {
		raw, err := os.ReadFile(res.ReviewPath)
		if err != nil {
			return fmt.Errorf("read review output: %w", err)
		}
		review, err = changestack.LoadReviewJSONReader(string(raw))
		if err != nil {
			return err
		}
	}
	merged, err := marshalMerged(security, review, p.getLayerDiagrams())
	if err != nil {
		return err
	}
	findingsPath := filepath.Join(p.runArtifactDir(), "findings-output.json")
	if err := writeJSONFile(findingsPath, merged); err != nil {
		return err
	}
	p.setResult(Result{FindingsPath: findingsPath})
	p.opts.progress("findings written")
	return nil
}

// execFor resolves the runner for a pass: the injected test fake wins,
// otherwise the configured subprocess adapter runs.
func (p *Pipeline) execFor(name PassName, cfg RunnerConfig) AgentRunner {
	var inner AgentRunner
	if p.opts.Exec != nil {
		if fake, ok := p.opts.Exec[name]; ok && fake != nil {
			inner = fake
		}
	}
	if inner == nil {
		// Addressable so the StreamedRunner sink reaches the adapter. The
		// pass name scopes the staged prompt file for attach delivery.
		cfg.pass = name
		inner = &cfg
	}
	if p.opts.OnPassLog == nil && p.opts.OnPassInputs == nil {
		return inner
	}
	return loggedRunner{name: name, inner: inner, p: p}
}

// loggedRunner records every harness invocation's stdout (and failure)
// through Options.OnPassLog — the capture point for CI-style pass logs.
// It wraps the resolved runner, whatever tier produced it, so attempts and
// second opinions land in the same pass log. StreamedRunner adapters emit
// their stdout live: the pass log grows while the harness runs instead of
// landing in one batch at exit.
type loggedRunner struct {
	name  PassName
	inner AgentRunner
	p     *Pipeline
}

func (l loggedRunner) Run(ctx context.Context, prompt string) (string, error) {
	// Input inspector (QALAMIO-65): fire before the harness starts, so the
	// prompt, command line, and staged payloads are queryable mid-run.
	l.p.firePassInputs(l.name, l.p.captureInvocation(l.name, l.inner, prompt))
	hook := l.p.opts.OnPassLog
	if hook == nil {
		return l.inner.Run(ctx, prompt)
	}
	// Header first, exactly where it sat when invocations logged in one
	// batch — the concatenated log is byte-identical, just earlier.
	hook(l.name, invocationHeader(l.inner))
	var streamed atomic.Bool
	if sr, ok := l.inner.(StreamedRunner); ok {
		ps := newPassLogStreamer(func(chunk string) {
			streamed.Store(true)
			hook(l.name, chunk)
		})
		sr.SetOutputSink(ps)
		defer func() {
			ps.flush()
			sr.SetOutputSink(nil)
		}()
	}
	out, err := l.inner.Run(ctx, prompt)
	if err != nil {
		hook(l.name, fmt.Sprintf("\n[harness error] %v\n", err))
	} else if !streamed.Load() {
		// Non-streaming runners (test fakes) log their output in one batch.
		hook(l.name, out)
	}
	return out, err
}

// unwrap exposes the decorated runner so harness detection (see
// bootstrap.go innerRunner) reaches the concrete adapter.
func (l loggedRunner) unwrap() AgentRunner { return l.inner }

// invocationHeader names the runner behind one invocation: the harness
// bin/model for subprocess adapters, a marker for test fakes.
func invocationHeader(inner AgentRunner) string {
	var bin, model string
	ok := false
	switch c := inner.(type) {
	case RunnerConfig:
		bin, model, ok = c.Bin, c.Model, true
	case *RunnerConfig:
		if c != nil {
			bin, model, ok = c.Bin, c.Model, true
		}
	}
	if !ok {
		return "[fake runner]\n"
	}
	return fmt.Sprintf("[harness %s · model %s]\n", bin, model)
}

// passLogStreamer coalesces raw harness stdout into OnPassLog chunks: at
// most one flush per 200ms (plus the caller's final flush), so a verbose
// harness cannot turn every spinner tick into a database append plus a
// full-log SSE frame. Safe for concurrent writes — exec's stdout copy
// goroutine is the only writer, but the final flush races the timer.
type passLogStreamer struct {
	hook  func(chunk string)
	mu    sync.Mutex
	buf   bytes.Buffer
	timer *time.Timer
}

func newPassLogStreamer(hook func(chunk string)) *passLogStreamer {
	return &passLogStreamer{hook: hook}
}

// Write implements io.Writer (the exec stdout sink).
func (s *passLogStreamer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	if s.timer == nil {
		s.timer = time.AfterFunc(200*time.Millisecond, s.flush)
	}
	return len(p), nil
}

// flush publishes everything buffered so far. Safe to call twice.
func (s *passLogStreamer) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.buf.Len() == 0 {
		return
	}
	s.hook(s.buf.String())
	s.buf.Reset()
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
	// The full bounded diff rides the security/review prompts as one
	// staged file (@-reference, QALAMIO-60 delivery): each pass is a
	// single harness invocation over the whole change — no slicing.
	DiffText      string
	DocumentPaths []string
	DocumentsJSON []byte
}

func (s stagedRun) remove() { os.RemoveAll(s.Dir) }

// stageInputsFromRaw stages already-rendered diff bytes into a private
// 0700 run directory: the diff, the derived trusted manifest, and nothing
// else. Deterministic — the same bytes always produce the same manifest.
func (p *Pipeline) stageInputsFromRaw(raw string, snapshots ...RunSnapshot) (stagedRun, *ReviewContext, DiffManifest, error) {
	runDir, inputs, scratch, err := stageRunDir()
	if err != nil {
		return stagedRun{}, nil, DiffManifest{}, err
	}
	// The model-facing diff is bounded (see boundDiff): a branch-wide scope
	// can reach megabytes, which the fast reviewer cannot ingest. The
	// manifest below is always built from the full diff and stays
	// authoritative; elisions are marked in place.
	bounded := boundDiff([]byte(raw), maxDiffBytes, maxDiffFileBytes)
	diffPath, err := stageFile(inputs, "review.diff", bounded)
	if err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, err
	}
	reviewCtx := BuildReviewContext(raw, DefaultContextBudget)
	reviewCtx.recordContentCoverage([]byte(raw), bounded)
	if len(reviewCtx.Omitted) > 0 {
		p.opts.progress(fmt.Sprintf("partial review coverage: %d files have truncated or omitted diff content; the evidence index retains every file", len(reviewCtx.Omitted)))
	}
	if _, err := stageFile(inputs, "manifest.json", reviewCtx.JSON()); err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, err
	}
	manifest, err := BuildManifest(raw)
	if err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, fmt.Errorf("build manifest: %w", err)
	}
	// Compact per-file index for the layering pass: grouping needs only
	// identity and counts, not the manifest's full payload.
	if _, err := stageFile(inputs, "file-index.json", fileIndexJSON(manifest.Files)); err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, err
	}

	var documents []string
	if len(snapshots) > 0 {
		snap := snapshots[0]
		data := []byte("[]")
		if snap.DocumentsHash != "" {
			data, err = os.ReadFile(filepath.Join(RunArtifactDir(p.opts.OutDir, snap.RunID), "documents.json"))
			if err == nil && HashDiff(string(data)) != snap.DocumentsHash {
				err = fmt.Errorf("persisted documentation no longer matches snapshot; start a fresh run")
			}
		}
		if err == nil {
			documents, err = restoreDocumentation(inputs, data)
		}
	} else {
		documents, err = stageDocumentation(p.opts.RepoPath, inputs)
	}
	if err != nil {
		os.RemoveAll(runDir)
		return stagedRun{}, nil, DiffManifest{}, fmt.Errorf("stage documentation: %w", err)
	}
	st := stagedRun{Dir: runDir, InputsDir: inputs, ScratchDir: scratch, DiffPath: diffPath, DiffText: string(bounded), DocumentPaths: documents}
	st.DocumentsJSON, err = encodeDocumentation(st)
	if err == nil {
		_, err = stageFile(inputs, "project-documents.json", st.DocumentsJSON)
	}
	if err != nil {
		st.remove()
		return stagedRun{}, nil, DiffManifest{}, err
	}
	return st, reviewCtx, manifest, nil
}

// evidenceTable renders the compact trusted evidence index embedded in the
// analysis prompts: one line per file with its id, path, counts, and the
// evidence ranges the model may cite.
func evidenceTable(files []ContextFile) string {
	var b bytes.Buffer
	for _, cf := range files {
		fmt.Fprintf(&b, "%s\t%s\t%s +%d/-%d", cf.ID, cf.Path, cf.Status, cf.Added, cf.Deleted)
		if cf.ContentCoverage != "" {
			fmt.Fprintf(&b, "\tcontent=%s", cf.ContentCoverage)
		}
		for _, ev := range cf.Evidence {
			if ev.InsertionPoint > 0 {
				fmt.Fprintf(&b, "\t%s %s %d-%d (insert at %d)", ev.ID, ev.Side, ev.Start, ev.End, ev.InsertionPoint)
			} else {
				fmt.Fprintf(&b, "\t%s %s %d-%d", ev.ID, ev.Side, ev.Start, ev.End)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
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

// stageLayerContext builds the layers-with-content handoff — the
// validated grouping with every member file's unified diff attached by
// its manifest id — and stages it next to layers.json. Every site that
// stages the layers copy stages the handoff too, so downstream passes
// (diagrams, security, review) always find it in the private inputs.
func (p *Pipeline) stageLayerContext(st stagedRun, layersRaw []byte) error {
	bounded, err := os.ReadFile(st.DiffPath)
	if err != nil {
		return fmt.Errorf("read staged diff: %w", err)
	}
	hydrated, err := changestack.LoadLayersJSONReader(string(layersRaw))
	if err != nil {
		return fmt.Errorf("staged layers invalid: %w", err)
	}
	raw, err := json.Marshal(BuildLayerContext(string(bounded), p.manifest, hydrated))
	if err != nil {
		return fmt.Errorf("render layer context: %w", err)
	}
	if _, err := stageFile(st.InputsDir, "layers-content.json", raw); err != nil {
		return err
	}
	return nil
}

// stagedLayerContextPath locates the staged layers-with-content handoff
// for passes that render prompts from it.
func stagedLayerContextPath(st stagedRun) (string, error) {
	path := filepath.Join(st.InputsDir, "layers-content.json")
	if !fileExists(path) {
		return "", fmt.Errorf("staged layer context not found (layering must land first)")
	}
	return path, nil
}

// loadStagedLayerContext reads the staged handoff doc. Analysis passes
// run only after grouping landed, so a missing or invalid doc is a
// staging bug the caller reports, not a normal empty state.
func loadStagedLayerContext(st stagedRun) (LayerContextDoc, error) {
	path, err := stagedLayerContextPath(st)
	if err != nil {
		return LayerContextDoc{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return LayerContextDoc{}, fmt.Errorf("read staged layer context: %w", err)
	}
	var doc LayerContextDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return LayerContextDoc{}, fmt.Errorf("staged layer context invalid: %w", err)
	}
	return doc, nil
}

// stageLayersLegend renders the capability-grouping legend from the
// staged handoff doc and stages it once per pass; every batch prompt of
// the pass references the same file.
func (p *Pipeline) stageLayersLegend(runner AgentRunner, st stagedRun, pass PassName) (string, error) {
	doc, err := loadStagedLayerContext(st)
	if err != nil {
		return "", fmt.Errorf("%s pass needs the layer handoff: %w", pass, err)
	}
	return p.promptPayload(pass, runner, st, fmt.Sprintf("%s-layers.md", pass), []byte(layersLegendText(doc)))
}

// startPass marks one pass running (new attempt) and persists the state.
func (p *Pipeline) startPass(name PassName) {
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

// failPassSoft records a failed pass WITHOUT failing the run — the
// enhancement-only pass (diagrams) keeps its failed row and retry
// affordance while the run continues and the merge proceeds without it.
func (p *Pipeline) failPassSoft(name PassName, err error) error {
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
	res := p.result
	res.OutDir = p.opts.OutDir
	res.RunID = p.snapshot.RunID
	return Outcome{Result: res, Passes: out}
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

// marshalMerged renders the merged server findings from the validated pass
// outputs. Layer diagrams drawn during layering ride along when present;
// otherwise the security pass's diagrams (if any) survive the merge.
func marshalMerged(security *changestack.SecurityOutput, review *changestack.ReviewOutput, layerDiagrams []changestack.LayerDiagramsIn) ([]byte, error) {
	merged := changestack.MergeFindings(security, review)
	if len(layerDiagrams) > 0 {
		merged.Diagrams = layerDiagrams
	}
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
	// Atomic write: concurrent merges (a finishing sibling plus a lone
	// retry) must never expose a torn artifact to readers.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*.json")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write([]byte(pretty.String())); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
