package layergen

// Prompt-quality fixtures: every file in testdata/prompt-quality is a
// deterministic fake-runner response validated against the fixed fixture
// diff — no provider is called. Files named *-accept-*.json must pass
// strict validation; files named *-reject-*.json must fail it.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptQualityFixtures(t *testing.T) {
	rc := fixtureContext(t)
	layerIDs := map[int]bool{1: true, 2: true}
	entries, err := os.ReadDir("testdata/prompt-quality")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 20 {
		t.Fatalf("expected the full fixture corpus, found %d files", len(entries))
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "prompt-quality", name))
			if err != nil {
				t.Fatal(err)
			}
			validate := pickValidator(name, rc, layerIDs)
			if validate == nil {
				t.Fatalf("fixture name must start with layers-, security-, or review-")
			}
			err = validate(raw)
			accept := strings.Contains(name, "-accept-")
			if accept && err != nil {
				t.Fatalf("fixture should validate, got: %v", err)
			}
			if !accept && err == nil {
				t.Fatalf("fixture should be rejected")
			}
		})
	}
}

func pickValidator(name string, rc *ReviewContext, layerIDs map[int]bool) func([]byte) error {
	switch {
	case strings.HasPrefix(name, "layers-"):
		return func(raw []byte) error {
			_, err := validateLayersResponse(raw, rc)
			return err
		}
	case strings.HasPrefix(name, "security-"):
		return func(raw []byte) error {
			return validateSecurityResponse(raw, rc, layerIDs)
		}
	case strings.HasPrefix(name, "review-"):
		return func(raw []byte) error {
			return validateReviewResponse(raw, rc, layerIDs)
		}
	default:
		return nil
	}
}

func TestDecodeStrictRejectsTrailingContent(t *testing.T) {
	var v strictReview
	if err := decodeStrict([]byte(`{"findings":[]}`), &v); err != nil {
		t.Fatalf("single object should decode: %v", err)
	}
	if err := decodeStrict([]byte(`{"findings":[]} {"findings":[]}`), &v); err == nil {
		t.Fatal("trailing JSON must be rejected")
	}
	if err := decodeStrict([]byte(`{"findings":[],"extra":1}`), &v); err == nil {
		t.Fatal("unknown fields must be rejected")
	}
	if err := decodeStrict([]byte("{\xff\xfe}"), &v); err == nil {
		t.Fatal("invalid UTF-8 must be rejected")
	}
}

func TestValidateLayersResponseExactCoverage(t *testing.T) {
	rc := fixtureContext(t)
	// The accepted fixture is the template; corrupt one aspect at a time.
	base := mustFixture(t, "layers-accept-exact.json")
	if _, err := validateLayersResponse(base, rc); err != nil {
		t.Fatalf("exact fixture should pass: %v", err)
	}

	// A file the diff does not contain.
	withGhost := strings.Replace(string(base), `"path":"old.go"`, `"path":"ghost.go"`, 1)
	if _, err := validateLayersResponse([]byte(withGhost), rc); err == nil {
		t.Fatal("unknown path must be rejected")
	}

	// Duplicate layer IDs.
	dupID := strings.Replace(string(base), `"id":2`, `"id":1`, 1)
	if _, err := validateLayersResponse([]byte(dupID), rc); err == nil {
		t.Fatal("duplicate layer ids must be rejected")
	}

	// Unknown risk enum.
	badRisk := strings.Replace(string(base), `"Low risk"`, `"No risk"`, 1)
	if _, err := validateLayersResponse([]byte(badRisk), rc); err == nil {
		t.Fatal("unknown risk must be rejected")
	}

	// Gitignored entries must reference reported files.
	badIgnored := strings.Replace(string(base), `"gitignored":[]`, `"gitignored":[{"path":"ghost.go","reason":"r"}]`, 1)
	if _, err := validateLayersResponse([]byte(badIgnored), rc); err == nil {
		t.Fatal("gitignored ghost path must be rejected")
	}
}

func TestValidateSecurityResponseLegacyLimits(t *testing.T) {
	rc := fixtureContext(t)
	layerIDs := map[int]bool{1: true, 2: true}
	base := mustFixture(t, "security-accept-concern.json")
	if err := validateSecurityResponse(base, rc, layerIDs); err != nil {
		t.Fatalf("valid concern should pass: %v", err)
	}

	// "+ N more" placeholder paths are forbidden.
	withMore := strings.Replace(string(base), `"files":["cmd/app.go"]`, `"files":["cmd/app.go","+ 3 more"]`, 1)
	if err := validateSecurityResponse([]byte(withMore), rc, layerIDs); err == nil {
		t.Fatal("'+ N more' placeholder must be rejected")
	}

	// Layer references must exist.
	badLayer := strings.Replace(string(base), `"layerId":1`, `"layerId":9`, 1)
	if err := validateSecurityResponse([]byte(badLayer), rc, layerIDs); err == nil {
		t.Fatal("unknown layerId must be rejected")
	}

	// Old-side evidence is valid only within old-side hunks.
	oldSide := strings.Replace(string(base), `cmd/app.go:new:L3-L4`, `old.go:old:L1-L2`, 1)
	if err := validateSecurityResponse([]byte(oldSide), rc, layerIDs); err != nil {
		t.Fatalf("old-side evidence should pass: %v", err)
	}
	inverted := strings.Replace(string(base), `cmd/app.go:new:L3-L4`, `cmd/app.go:new:L4-L3`, 1)
	if err := validateSecurityResponse([]byte(inverted), rc, layerIDs); err == nil {
		t.Fatal("inverted evidence range must be rejected")
	}
}

func TestValidateReviewResponseSimplificationCap(t *testing.T) {
	rc := fixtureContext(t)
	layerIDs := map[int]bool{1: true}
	mk := func(id string) strictFinding {
		return strictFinding{
			ID: id, Severity: "trivial", File: "cmd/app.go", Line: 5,
			Title:  "Collapse duplicate nil checks",
			Detail: "Replace two consecutive nil guards with one; invariants are identical and a regression test pins behavior.",
			Status: "Informational", Labels: []string{"Simplification", "Optional"}, LayerID: 1,
		}
	}
	build := func(n int) []byte {
		fs := make([]strictFinding, n)
		for i := range fs {
			fs[i] = mk("REV-" + string(rune('1'+i)))
		}
		raw, _ := json.Marshal(strictReview{Findings: fs})
		return raw
	}
	if err := validateReviewResponse(build(3), rc, layerIDs); err != nil {
		t.Fatalf("three simplifications should pass: %v", err)
	}
	if err := validateReviewResponse(build(4), rc, layerIDs); err == nil {
		t.Fatal("four simplifications must be rejected (max three)")
	}
}

func mustFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "prompt-quality", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
