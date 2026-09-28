package layergen

// Schema v2 tests: strict decode/validation against the evidence
// registry, policy filters, Go-side mapping (including deletion-side
// insertion anchors and layer assignment), second-opinion triggers, and
// reconciliation semantics (corroborators never veto or inflate).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixtureRegistry(t *testing.T) *evidenceRegistry {
	t.Helper()
	return buildEvidenceRegistry(fixtureContext(t))
}

func secCandidate(evidence string) Candidate {
	return Candidate{
		Kind: "security", Severity: "critical", Confidence: "high",
		Title:           "Cross-project review read",
		Detail:          "e.g. when a caller supplies a review id owned by another project, the handler returns its comments because ownership is never checked, so private data leaks.",
		PrimaryEvidence: evidence,
		Preconditions:   []string{"The attacker can reach the handler and guess ids."},
		Remediation:     "Require the review to belong to the selected project before returning it.",
	}
}

func revCandidate() Candidate {
	return Candidate{
		Kind: "correctness", Severity: "major", Confidence: "high",
		Title:           "Lost update on the exit path",
		Detail:          "e.g. when run() fails twice in a row, the second error overwrites the first because the slice append is lost, so the caller sees a stale failure. Fix: append under the lock.",
		PrimaryEvidence: "e-1",
		PrimaryLine:     6,
		Verification:    "Trigger both failures; the latest must win.",
	}
}

func TestValidateCandidatesForPass(t *testing.T) {
	reg := fixtureRegistry(t)

	// Valid candidates pass for their own pass and are rejected on the other.
	if _, err := ValidateCandidatesForPass("security", []Candidate{secCandidate("e-1")}, reg); err != nil {
		t.Fatalf("security candidate should validate: %v", err)
	}
	if _, err := ValidateCandidatesForPass("review", []Candidate{secCandidate("e-1")}, reg); err == nil {
		t.Fatal("a security candidate must be rejected on the review pass")
	}

	// Forged evidence ids.
	if _, err := ValidateCandidatesForPass("security", []Candidate{secCandidate("e-999")}, reg); err == nil || !strings.Contains(err.Error(), "forged") {
		t.Fatalf("forged evidence must fail, got %v", err)
	}

	// Unknown enums and unsupported confidence.
	bad := secCandidate("e-1")
	bad.Severity = "moderate"
	if _, err := ValidateCandidatesForPass("security", []Candidate{bad}, reg); err == nil {
		t.Fatal("unknown severity must fail")
	}
	bad = secCandidate("e-1")
	bad.Confidence = "low"
	if _, err := ValidateCandidatesForPass("security", []Candidate{bad}, reg); err == nil {
		t.Fatal("unsupported confidence must fail")
	}

	// Missing required fields.
	bad = secCandidate("e-1")
	bad.Title = ""
	if _, err := ValidateCandidatesForPass("security", []Candidate{bad}, reg); err == nil {
		t.Fatal("empty title must fail")
	}

	// Secret echo and oversized text.
	bad = secCandidate("e-1")
	bad.Detail = "the token is AKIAIOSFODNN7EXAMPLE in plain text"
	if _, err := ValidateCandidatesForPass("security", []Candidate{bad}, reg); err == nil {
		t.Fatal("secret echo must fail")
	}
	bad = secCandidate("e-1")
	bad.Detail = strings.Repeat("x", maxTextLen+1)
	if _, err := ValidateCandidatesForPass("security", []Candidate{bad}, reg); err == nil {
		t.Fatal("oversized text must fail")
	}

	// Duplicates.
	if _, err := ValidateCandidatesForPass("security", []Candidate{secCandidate("e-1"), secCandidate("e-1")}, reg); err == nil {
		t.Fatal("duplicate candidates must fail")
	}

	// Decode: unsupported schema version and unknown fields.
	if _, err := DecodeCandidates([]byte(`{"schemaVersion":1,"candidates":[]}`)); err == nil {
		t.Fatal("schema version 1 must be rejected by the v2 decoder")
	}
	if _, err := DecodeCandidates([]byte(`{"schemaVersion":2,"candidates":[],"extra":1}`)); err == nil {
		t.Fatal("unknown fields must be rejected")
	}

	// QALAMIO-53: an unmarked empty candidates array is a loud failure —
	// the silent-empty contract that produced done passes with nothing
	// in them. Key drift (wrong envelope key) fails strict decode.
	if _, err := DecodeCandidates([]byte(`{"schemaVersion":2,"candidates":[]}`)); err == nil {
		t.Fatal("unmarked empty candidates must fail")
	}
	if _, err := DecodeCandidates([]byte(`{"schemaVersion":2,"findings":[]}`)); err == nil {
		t.Fatal("key drift must fail strict decode")
	}
	marked, err := DecodeCandidates([]byte(`{"schemaVersion":2,"candidates":[],"empty":true}`))
	if err != nil || len(marked) != 0 {
		t.Fatalf("explicit empty marker must decode: %v", err)
	}
}

func TestApplyPolicyFilters(t *testing.T) {
	drops := []string{}
	diag := func(msg string) { drops = append(drops, msg) }
	reg := fixtureRegistry(t)

	// New-side candidates without an exact line are dropped: publishing
	// them at the hunk start would misplace the comment (QALAMIO-75).
	noAnchor := revCandidate()
	noAnchor.PrimaryLine = 0
	kept := applyPolicyFilters([]Candidate{noAnchor}, reg, diag)
	if len(kept) != 0 || len(drops) != 1 || !strings.Contains(drops[0], "primaryLine") {
		t.Fatalf("new-side candidate without primaryLine must drop with diagnostic: %v", drops)
	}

	// Old-side candidates anchor at the insertion point; no line required.
	oldSide := revCandidate()
	oldSide.PrimaryEvidence = "e-2"
	oldSide.PrimaryLine = 0
	kept = applyPolicyFilters([]Candidate{oldSide}, reg, diag)
	if len(kept) != 1 {
		t.Fatalf("old-side candidate must survive without a line: %v", drops)
	}

	// Security candidates carry no line by schema; they are unaffected.
	kept = applyPolicyFilters([]Candidate{secCandidate("e-1")}, reg, diag)
	if len(kept) != 1 {
		t.Fatal("security candidate must not require primaryLine")
	}

	drops = nil
	// Security without preconditions or remediation is dropped.
	weak := secCandidate("e-1")
	weak.Preconditions = nil
	weak.Remediation = ""
	kept = applyPolicyFilters([]Candidate{weak}, reg, diag)
	if len(kept) != 0 || len(drops) != 1 {
		t.Fatalf("security candidate without precondition/remediation must drop: %v", drops)
	}

	// A defect claim without a verification step is dropped (QALAMIO-72:
	// completeness on structured fields, never phrasing).
	noVerif := revCandidate()
	noVerif.Verification = ""
	kept = applyPolicyFilters([]Candidate{noVerif}, reg, diag)
	if len(kept) != 0 || !strings.Contains(drops[len(drops)-1], "verification") {
		t.Fatalf("defect without verification must drop: %v", drops)
	}

	// Concise writing survives: no formulaic trigger phrase is required.
	terse := revCandidate()
	terse.Title = "Dropped first error"
	terse.Detail = "run() drops the first error when it fails twice in a row; append under the lock instead."
	kept = applyPolicyFilters([]Candidate{terse}, reg, diag)
	if len(kept) != 1 {
		t.Fatalf("concise defect with verification must survive: %v", drops)
	}

	// A simplification that would remove a protected control is dropped.
	danger := revCandidate()
	danger.Kind = "simplification"
	danger.Severity = "trivial"
	danger.Confidence = "high"
	danger.Title = "Drop the bounds check"
	danger.Detail = "remove the bounds check to save two lines; behavior is probably fine"
	kept = applyPolicyFilters([]Candidate{danger}, reg, diag)
	if len(kept) != 0 {
		t.Fatal("protected-control removal must drop")
	}

	// A legitimate simplification survives.
	ok := danger
	ok.Title = "Collapse duplicate branches"
	ok.Detail = "collapse two equivalent branches into one helper; validation and errors are preserved and a regression test pins behavior"
	kept = applyPolicyFilters([]Candidate{ok}, reg, diag)
	if len(kept) != 1 {
		t.Fatal("legitimate simplification must survive")
	}
}

func TestMapReviewCandidatesResolvesEvidence(t *testing.T) {
	reg := fixtureRegistry(t)
	rc := fixtureContext(t)
	_ = rc
	layerByFile := map[string]int{"cmd/app.go": 2, "old.go": 3}

	// New-side evidence anchors to the candidate's verified exact line
	// (QALAMIO-75) — never the hunk start.
	findings := mapReviewCandidates([]Candidate{revCandidate()}, reg, layerByFile, func(string) {})
	if len(findings) != 1 {
		t.Fatal("expected one finding")
	}
	f := findings[0]
	if f.ID != "REV-1" || f.File != "cmd/app.go" || f.Line != 6 || f.LayerID != 2 || f.Severity != "major" {
		t.Fatalf("mapping wrong: %+v", f)
	}
	if !strings.Contains(strings.Join(f.Labels, ","), "Correctness") {
		t.Fatalf("labels wrong: %v", f.Labels)
	}

	// Deletion-only evidence anchors to its insertion point.
	del := revCandidate()
	del.PrimaryEvidence = "e-3" // old-side range of the deleted file
	findings = mapReviewCandidates([]Candidate{del}, reg, layerByFile, func(string) {})
	if len(findings) != 1 || findings[0].File != "old.go" {
		t.Fatalf("deletion mapping wrong: %+v", findings)
	}
	if findings[0].Line <= 0 {
		t.Fatalf("deletion finding must anchor to a non-negative insertion point, got %d", findings[0].Line)
	}

	// Unknown layer falls back to 0 (no fabricated layer reference).
	findings = mapReviewCandidates([]Candidate{revCandidate()}, reg, map[string]int{}, func(string) {})
	if findings[0].LayerID != 0 {
		t.Fatalf("unlayered finding must use 0, got %d", findings[0].LayerID)
	}
}

func TestNeedsSecondOpinionTriggers(t *testing.T) {
	rc := fixtureContext(t)

	// Benign diff, no candidates: no trigger.
	if NeedsSecuritySecondOpinion(rc, nil) {
		t.Fatal("benign diff must not trigger the security second opinion")
	}
	if NeedsReviewSecondOpinion(rc, nil) {
		t.Fatal("benign diff must not trigger the review second opinion")
	}

	// A critical/major security candidate triggers security corroboration.
	if !NeedsSecuritySecondOpinion(rc, []Candidate{secCandidate("e-1")}) {
		t.Fatal("critical security candidate must trigger")
	}

	// A sensitive-surface path triggers even with no candidates.
	sensitive := BuildReviewContext(fixtureDiff+"diff --git a/auth/session.go b/auth/session.go\nnew file mode 100644\n--- /dev/null\n+++ b/auth/session.go\n@@ -0,0 +1,1 @@\n+package auth\n", 0)
	if !NeedsSecuritySecondOpinion(sensitive, nil) {
		t.Fatal("sensitive surface must trigger")
	}

	// Review corroboration needs a qualifying candidate category.
	risky := revCandidate()
	risky.Title = "Race in cache eviction"
	risky.Detail = "e.g. when two goroutines evict concurrently, the race loses writes, so the cache serves stale data. Fix: lock the eviction path."
	if !NeedsReviewSecondOpinion(rc, []Candidate{risky}) {
		t.Fatal("concurrency candidate must trigger review corroboration")
	}
	trivial := revCandidate()
	trivial.Severity = "trivial"
	if NeedsReviewSecondOpinion(rc, []Candidate{trivial}) {
		t.Fatal("trivial candidate must not trigger")
	}
}

func TestReconcile(t *testing.T) {
	diags := []string{}
	diag := func(msg string) { diags = append(diags, msg) }
	reg := fixtureRegistry(t)
	primary := []Candidate{secCandidate("e-1")}

	// Same root cause, same file: corroborated, severity not inflated.
	second := []Candidate{secCandidate("e-1")}
	second[0].Severity = "minor" // disagrees — must not raise or lower the primary
	merged := reconcile(primary, second, reg, diag)
	if len(merged) != 1 {
		t.Fatalf("corroborated pair must merge into one, got %d", len(merged))
	}
	if merged[0].Severity != "critical" {
		t.Fatalf("severity must not be inflated by corroboration: %s", merged[0].Severity)
	}
	if !strings.Contains(merged[0].Verification, "Corroborated") {
		t.Fatalf("corroboration must be recorded: %q", merged[0].Verification)
	}

	// Second-opinion-only findings are kept as distinct candidates.
	only := secCandidate("e-1")
	only.Title = "Unvalidated redirect on logout"
	only.Detail = "e.g. when the logout next parameter is attacker-controlled, the redirect leaves the site because the target is not checked, so users land on hostile origins. Fix: allow-list targets."
	merged = reconcile(primary, []Candidate{only}, reg, diag)
	if len(merged) != 2 {
		t.Fatalf("second-only finding must be kept: %d", len(merged))
	}

	// Same wording but different files: kept distinct, never merged.
	other := secCandidate("e-4")
	other.Title = "Cross-project review read"
	merged = reconcile(primary, []Candidate{other}, reg, diag)
	if len(merged) != 2 {
		t.Fatalf("different-evidence agreement must stay distinct: %d", len(merged))
	}

	// Line-carrying candidates merge across evidence spans at the same
	// changed line: primaryLine values are global new-file line numbers.
	anchored := revCandidate() // e-1, line 6
	corro := revCandidate()
	corro.PrimaryEvidence = "e-2" // same file, different evidence range
	corro.Title = "Update lost on double failure"
	merged = reconcile([]Candidate{anchored}, []Candidate{corro}, reg, diag)
	if len(merged) != 1 || !strings.Contains(merged[0].Verification, "Corroborated") {
		t.Fatalf("same-line candidates must merge across evidence spans: %+v", merged)
	}

	// Different changed lines in one file stay distinct problems.
	elsewhere := revCandidate()
	elsewhere.PrimaryLine = 3
	merged = reconcile([]Candidate{anchored}, []Candidate{elsewhere}, reg, diag)
	if len(merged) != 2 {
		t.Fatalf("different lines must stay distinct: %d", len(merged))
	}

	// Line-less candidates corroborate on exact title agreement after
	// case/whitespace normalization — not a word-prefix heuristic.
	shouty := secCandidate("e-1")
	shouty.Title = "  CROSS-PROJECT   review READ "
	merged = reconcile(primary, []Candidate{shouty}, reg, diag)
	if len(merged) != 1 {
		t.Fatalf("normalized verbatim title agreement must corroborate: %d", len(merged))
	}
}

func TestPipelineStopsAnalysisWhenLayersFail(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := t.TempDir()
	layersFail := cannedRunner{out: "not json at all"}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  30 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   layersFail,
			PassSecurity: cannedRunner{cannedSecurity},
			PassReview:   cannedRunner{cannedReview},
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
	})
	_, err := pipe.Run(context.Background())
	if err == nil {
		t.Fatal("layer failure must fail the run")
	}
	snap := pipe.Snapshot()
	if snap.Passes[0].Status != PassFailed {
		t.Fatalf("layers should be failed: %+v", snap.Passes[0])
	}
	// Layering runs first: analysis never starts against an ungrouped
	// diff, so its passes stay pending with no artifacts.
	for i, name := range []PassName{PassDescribe, PassSecurity, PassReview} {
		if snap.Passes[i+1].Status != PassPending {
			t.Fatalf("%s must not run after a layer failure: %+v", name, snap.Passes)
		}
	}
	for _, name := range []string{"security-output.json", "review-output.json", "findings-output.json"} {
		if _, statErr := os.Stat(filepath.Join(out, name)); !os.IsNotExist(statErr) {
			t.Fatalf("no analysis artifacts may exist after a layer failure (%s)", name)
		}
	}
}

func TestReviewCandidateUsesSpecificVerifiedLine(t *testing.T) {
	reg := fixtureRegistry(t)
	candidate := revCandidate()
	candidate.PrimaryLine = 6
	got, err := ValidateCandidatesForPass("review", []Candidate{candidate}, reg)
	if err != nil {
		t.Fatal(err)
	}
	findings := mapReviewCandidates(got, reg, nil, func(string) {})
	if len(findings) != 1 || findings[0].Line != 6 {
		t.Fatalf("finding must attach to offending line 6, not hunk start: %+v", findings)
	}
	for _, line := range []int{-1, 8, 999} {
		candidate.PrimaryLine = line
		if _, err := ValidateCandidatesForPass("review", []Candidate{candidate}, reg); err == nil {
			t.Fatalf("unverified line %d accepted", line)
		}
	}
	candidate.PrimaryEvidence = "e-3"
	candidate.PrimaryLine = 1
	if _, err := ValidateCandidatesForPass("review", []Candidate{candidate}, reg); err == nil {
		t.Fatal("old-side evidence cannot authorize a new-side line")
	}
}
