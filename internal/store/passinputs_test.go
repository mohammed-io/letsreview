package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Pass inputs must round-trip per (run, pass, invocation), dedupe payload
// content per run by sha256, replace a re-captured invocation (retry), and
// cascade away with their run row.
func TestPassInputsRoundTripDedupeAndCascade(t *testing.T) {
	db := openFile(t, nil)
	projectID, branchID := seedProjectBranch(t, db, t.TempDir(), "main")
	rowID := seedRun(t, db, projectID, branchID, "runinputs1", time.Now())

	if err := db.AppendPassInputs(rowID, "layers", PassInputs{
		Invocation: 1,
		Bin:        "agy",
		Args:       []string{"-p", "prompt with spaces", "--sandbox"},
		Dir:        "/tmp/run-1",
		Prompt:     "layering prompt",
		Files: []PassInputFile{
			{Name: "layering-index.json", Size: 18, Content: `[{"id":"file-1"}]`},
		},
	}); err != nil {
		t.Fatalf("append layers inputs: %v", err)
	}

	// The same payload content staged by another pass (review.diff and
	// security.diff ride the same diff) dedupes into one blob per run.
	diffContent := strings.Repeat("d", 4096)
	if err := db.AppendPassInputs(rowID, "security", PassInputs{
		Invocation: 1,
		Bin:        "agy",
		Args:       []string{"-p", "security prompt"},
		Dir:        "/tmp/run-1",
		Prompt:     "security prompt",
		Files: []PassInputFile{
			{Name: "security.diff", Size: len(diffContent), Content: diffContent},
			{Name: "security.evidence.md", Size: 5, Content: "evict"},
		},
	}); err != nil {
		t.Fatalf("append security inputs: %v", err)
	}
	// Truncated flags survive even when the content dedupes with another
	// pass's file.
	if err := db.AppendPassInputs(rowID, "review", PassInputs{
		Invocation: 1,
		Dir:        "/tmp/run-1",
		Prompt:     "review prompt",
		Files: []PassInputFile{
			// Same bytes as security.diff: dedupes into the same blob. The
			// store keeps the caller's truncated flag as given (the cap
			// lives in the layergen capture).
			{Name: "review.diff", Size: len(diffContent) + 999, Truncated: true, Content: diffContent},
		},
	}); err != nil {
		t.Fatalf("append review inputs: %v", err)
	}
	var blobs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pipeline_input_blobs WHERE run_row_id = ?`, rowID).Scan(&blobs); err != nil {
		t.Fatal(err)
	}
	if blobs != 3 { // index JSON + diff + evidence — diff stored once
		t.Fatalf("expected 3 deduped blobs, got %d", blobs)
	}

	// Round-trip preserves every field, ordered by invocation.
	got, err := db.GetPassInputs(rowID, "security")
	if err != nil {
		t.Fatalf("get security inputs: %v", err)
	}
	if len(got) != 1 || got[0].Invocation != 1 || got[0].Bin != "agy" {
		t.Fatalf("security invocation = %+v", got)
	}
	if strings.Join(got[0].Args, "|") != "-p|security prompt" {
		t.Fatalf("args round-trip = %v", got[0].Args)
	}
	if got[0].Dir != "/tmp/run-1" || got[0].Prompt != "security prompt" {
		t.Fatalf("dir/prompt round-trip = %q/%q", got[0].Dir, got[0].Prompt)
	}
	if len(got[0].Files) != 2 || got[0].Files[0].Name != "security.diff" || got[0].Files[0].Content != diffContent {
		t.Fatalf("files round-trip = %+v", got[0].Files)
	}

	// Truncated flags survive.
	review, err := db.GetPassInputs(rowID, "review")
	if err != nil {
		t.Fatalf("get review inputs: %v", err)
	}
	if !review[0].Files[0].Truncated {
		t.Fatal("truncated flag lost")
	}

	// A retry (invocation 2) appends; re-capturing invocation 1 replaces it.
	if err := db.AppendPassInputs(rowID, "review", PassInputs{
		Invocation: 2, Prompt: "retry prompt",
	}); err != nil {
		t.Fatalf("append retry inputs: %v", err)
	}
	if err := db.AppendPassInputs(rowID, "review", PassInputs{
		Invocation: 1, Prompt: "replaced prompt", Files: []PassInputFile{{Name: "review.diff", Size: 2, Content: "rr"}},
	}); err != nil {
		t.Fatalf("replace invocation 1: %v", err)
	}
	review, err = db.GetPassInputs(rowID, "review")
	if err != nil {
		t.Fatalf("get review inputs after replace: %v", err)
	}
	if len(review) != 2 {
		t.Fatalf("expected 2 review invocations, got %d", len(review))
	}
	if review[0].Prompt != "replaced prompt" || review[0].Files[0].Content != "rr" {
		t.Fatalf("invocation 1 replacement failed: %+v", review[0])
	}
	if review[1].Prompt != "retry prompt" {
		t.Fatalf("invocation 2 lost: %+v", review[1])
	}

	// A pass that never started is ErrNotFound, mirroring GetPassLog.
	if _, err := db.GetPassInputs(rowID, "describe"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing pass inputs: got %v, want ErrNotFound", err)
	}
	if _, err := db.GetPassInputs(rowID+123, "layers"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing run inputs: got %v, want ErrNotFound", err)
	}

	// Retention: deleting the run deletes invocations, files, and blobs.
	if _, err := db.Exec(`DELETE FROM pipeline_runs WHERE id = ?`, rowID); err != nil {
		t.Fatalf("delete run: %v", err)
	}
	for _, table := range []string{"pipeline_pass_inputs", "pipeline_pass_input_files", "pipeline_input_blobs"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s kept %d rows after run deletion (cascade broken)", table, n)
		}
	}
}
