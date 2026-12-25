package layergen

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"path/filepath"
)

//go:embed prompts/security.txt
var securityPrompt string

// SecurityPass runs the diff security pass in one invocation over all
// staged JSONL parts: candidates are validated against the global
// evidence registry, then policy-filtered, optionally corroborated by a
// second opinion, and mapped into the public concern shape by Go.
type SecurityPass struct{}

// Name, Title, and Label are data on the pass (QALAMIO-67); the registry
// in pass.go reads them so no call site duplicates display names.
func (SecurityPass) Name() PassName { return PassSecurity }
func (SecurityPass) Title() string  { return "Security analysis" }
func (SecurityPass) Label() string  { return "security" }

// Run analyzes the staged diff for security concerns and writes
// security-output.json.
func (SecurityPass) Run(ctx context.Context, env passEnv) error {
	p := env.p
	st := env.st
	runner := p.execFor(PassSecurity, env.runners[PassSecurity])
	p.opts.progress("security pass (AI agent)")
	p.startPass(PassSecurity)
	cands, covered, batchErr := p.collectLayerCandidates(ctx, runner, st, PassSecurity, securityPrompt, true)
	p.emitCoverage(PassSecurity, covered, len(p.reviewCtx.Files)-covered)
	reg := p.reg
	kept := cands
	diag := func(msg string) { p.opts.progress(msg) }
	kept = applyPolicyFilters(kept, reg, diag)
	second := p.runCorroboration(ctx, PassSecuritySecond, p.opts.SecuritySecond, st, kept, NeedsSecuritySecondOpinion(p.reviewCtx, kept))
	kept = reconcile(kept, second, reg, diag)
	p.mu.Lock()
	p.securityCands = kept
	layerByFile := p.layerByFile
	p.mu.Unlock()
	art, err := json.Marshal(securityArtifact(mapSecurityCandidates(kept, reg, layerByFile, diag)))
	if err != nil {
		return p.failPass(PassSecurity, err)
	}
	securityPath := filepath.Join(p.runArtifactDir(), "security-output.json")
	if err := writeJSONFile(securityPath, art); err != nil {
		return p.failPass(PassSecurity, err)
	}
	p.setResult(Result{SecurityPath: securityPath})
	if err := p.doMerge(); err != nil {
		return p.failPass(PassSecurity, fmt.Errorf("publish security findings: %w", err))
	}
	if batchErr != nil {
		return p.failPass(PassSecurity, fmt.Errorf("security layer batches: %w", batchErr))
	}
	p.finishPass(PassSecurity)
	p.opts.progress("security written")
	return nil
}
