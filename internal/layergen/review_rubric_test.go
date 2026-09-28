package layergen

// QALAMIO-70: the review pass prompt is a compact publication rubric, and
// the pass's candidate boundary publishes supported defects, rejects
// incomplete output, and treats an explicit empty result as a valid clean
// review. Tests observe the rendered pass input and the written artifacts
// at the existing pipeline seam.

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The rendered review-pass input must carry the publication rubric and the
// output contract; losing any part silently weakens the review.
func TestReviewPromptCarriesPublicationRubric(t *testing.T) {
	prompt := renderPrompt(reviewPrompt, nil)
	for _, marker := range []string{
		"PUBLICATION RULE",
		"Trigger", "Cause", "Impact", "Evidence", "Fix",
		"Falsify before publishing",
		"at most three", // simplification cap
		`"empty": true`, // explicit clean-result contract
		`"schemaVersion": 2`,
	} {
		if !strings.Contains(prompt, marker) {
			t.Fatalf("review prompt lost rubric/contract marker %q", marker)
		}
	}
	// The rubric must not regress into a defect-type catalogue: the old
	// checklist enumerated failure classes instead of demanding evidence.
	for _, catalogue := range []string{"Check error handling", "Check authentication"} {
		if strings.Contains(prompt, catalogue) {
			t.Fatalf("review prompt regressed to catalogue style (%q)", catalogue)
		}
	}
}

// A valid explicit empty result is a successful clean review: the pass
// finishes, and the merged artifacts publish zero findings instead of
// failing or padding.
func TestReviewPassPublishesValidEmptyResult(t *testing.T) {
	repo := gitRepoWithChanges(t)
	out := t.TempDir()
	empty := cannedRunner{"```json\n" + `{"schemaVersion":2,"candidates":[],"empty":true}` + "\n```\n"}
	pipe := NewPipeline(Options{
		RepoPath: repo,
		OutDir:   out,
		Timeout:  30 * time.Second,
		Exec: map[PassName]AgentRunner{
			PassLayers:   cannedRunner{cannedLayers},
			PassDescribe: cannedRunner{cannedDescribe},
			PassSecurity: empty,
			PassReview:   empty,
			PassDiagrams: cannedRunner{cannedDiagrams},
		},
	})
	res, err := pipe.Run(context.Background())
	if err != nil {
		t.Fatalf("explicit empty result must succeed: %v", err)
	}
	for _, pass := range pipe.Snapshot().Passes {
		if pass.Name == PassSecurity || pass.Name == PassReview {
			if pass.Status != PassDone {
				t.Fatalf("%s must be done on a valid empty result: %+v", pass.Name, pass)
			}
		}
	}
	merged, err := os.ReadFile(res.Result.FindingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), `"findings": []`) || !strings.Contains(string(merged), `"concerns": []`) {
		t.Fatalf("clean review must publish no findings or concerns: %s", merged)
	}
	// The per-pass artifacts exist and publish empty shapes: the empty
	// marker is wire-format (stripped at decode), the artifacts are the
	// published result.
	if raw, err := os.ReadFile(res.Result.ReviewPath); err != nil || !strings.Contains(string(raw), `"findings": []`) {
		t.Fatalf("review artifact must publish no findings (err=%v): %s", err, raw)
	}
	if raw, err := os.ReadFile(res.Result.SecurityPath); err != nil || !strings.Contains(string(raw), `"concerns": []`) {
		t.Fatalf("security artifact must publish no concerns (err=%v): %s", err, raw)
	}
}
