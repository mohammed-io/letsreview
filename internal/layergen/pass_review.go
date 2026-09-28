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
	prompt, err := p.analysisPrompt(runner, st, PassReview, reviewPrompt)
	if err != nil {
		return p.failPass(PassReview, err)
	}
	reviewWith, reviewElided := reviewContextCoverage(p.reviewCtx)
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassReview, reviewWith, reviewElided)
	if err != nil {
		return p.failPass(PassReview, fmt.Errorf("%s pass: %w", PassReview, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return p.failPass(PassReview, fmt.Errorf("%s pass: %w", PassReview, err))
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		return p.failPass(PassReview, fmt.Errorf("review pass produced invalid output: %w", err))
	}
	p.mu.Lock()
	reg := p.reg
	p.mu.Unlock()
	kept, err := ValidateCandidatesForPass("review", cands, reg)
	if err != nil {
		return p.failPass(PassReview, fmt.Errorf("review pass produced invalid output: %w", err))
	}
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
	p.finishPass(PassReview)
	p.setResult(Result{ReviewPath: reviewPath})
	p.opts.progress("review written")
	return nil
}
