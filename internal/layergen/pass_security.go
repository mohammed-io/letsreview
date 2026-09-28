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

// SecurityPass runs the diff security pass in one invocation over the
// whole bounded diff: candidates are validated against the global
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
	prompt, err := p.analysisPrompt(runner, st, PassSecurity, securityPrompt)
	if err != nil {
		return p.failPass(PassSecurity, err)
	}
	securityWith, securityElided := reviewContextCoverage(p.reviewCtx)
	out, err := runner.Run(ctx, prompt)
	p.emitCoverage(PassSecurity, securityWith, securityElided)
	if err != nil {
		return p.failPass(PassSecurity, fmt.Errorf("%s pass: %w", PassSecurity, err))
	}
	raw, err := extractJSON(out)
	if err != nil {
		return p.failPass(PassSecurity, fmt.Errorf("%s pass: %w", PassSecurity, err))
	}
	cands, err := DecodeCandidates(raw)
	if err != nil {
		return p.failPass(PassSecurity, fmt.Errorf("security pass produced invalid output: %w", err))
	}
	p.mu.Lock()
	reg := p.reg
	p.mu.Unlock()
	kept, err := ValidateCandidatesForPass("security", cands, reg)
	if err != nil {
		return p.failPass(PassSecurity, fmt.Errorf("security pass produced invalid output: %w", err))
	}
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
	p.finishPass(PassSecurity)
	p.setResult(Result{SecurityPath: securityPath})
	p.opts.progress("security written")
	return nil
}
