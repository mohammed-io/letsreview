package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
)

//go:embed prompts/review.txt
var reviewPrompt string

// ReviewPass runs the strict bug-hunting pass: v2 candidates are
// validated, policy-filtered, optionally corroborated by a second
// opinion, and mapped into the public finding shape by Go (evidence
// resolved to files and lines; deletion findings anchored to their
// insertion points). It reads only the staged diff and manifest — never
// the security pass's output.
type ReviewPass struct{}

// Name, Title, and Label are data on the pass (QALAMIO-67); the registry
// in pass.go reads them so no call site duplicates display names.
func (ReviewPass) Name() PassName { return PassReview }
func (ReviewPass) Title() string  { return "Code review" }
func (ReviewPass) Label() string  { return "review" }

// Run hunts the staged diff for bugs and writes review-output.json.
func (ReviewPass) Run(ctx context.Context, env passEnv) error {
	p := env.p
	st := env.st
	runner := p.execFor(PassReview, env.runners[PassReview])
	p.opts.progress("review pass (AI agent)")
	p.startPass(PassReview)
	cands, covered, batchErr := p.collectLayerCandidates(ctx, runner, st, PassReview, reviewPrompt, true)
	p.emitCoverage(PassReview, covered, len(p.reviewCtx.Files)-covered)
	reg := p.reg
	kept := cands
	diag := func(msg string) { p.opts.progress(msg) }
	kept = applyPolicyFilters(kept, reg, diag)
	second := p.runCorroboration(ctx, PassReviewSecond, p.opts.ReviewSecond, st, kept, NeedsReviewSecondOpinion(p.reviewCtx, kept))
	kept = reconcile(kept, second, reg, diag)
	p.mu.Lock()
	p.reviewCands = kept
	layerByFile := p.layerByFile
	p.mu.Unlock()
	art, err := json.Marshal(reviewArtifact(mapReviewCandidates(kept, reg, layerByFile, diag)))
	if err != nil {
		return p.failPass(PassReview, err)
	}
	reviewPath := filepath.Join(p.runArtifactDir(), "review-output.json")
	if err := writeJSONFile(reviewPath, art); err != nil {
		return p.failPass(PassReview, err)
	}
	p.setResult(Result{ReviewPath: reviewPath})
	if err := p.doMerge(); err != nil {
		return p.failPass(PassReview, fmt.Errorf("publish review findings: %w", err))
	}
	if batchErr != nil {
		return p.failPass(PassReview, fmt.Errorf("review layer batches: %w", batchErr))
	}
	p.finishPass(PassReview)
	p.opts.progress("review written")
	return nil
}
