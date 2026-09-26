package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Pass logs must round-trip per (run, pass), append across invocations,
// keep the tail when the cap is exceeded, and report ErrNotFound for a
// pass that never logged.
func TestPassLogRoundTripAndCap(t *testing.T) {
	db := openFile(t, nil)
	projectID, branchID := seedProjectBranch(t, db, t.TempDir(), "main")
	rowID := seedRun(t, db, projectID, branchID, "runlog1", time.Now())

	if err := db.AppendPassLog(rowID, "layers", "first invocation\n"); err != nil {
		t.Fatalf("append first: %v", err)
	}
	if err := db.AppendPassLog(rowID, "layers", "[harness error] boom\n"); err != nil {
		t.Fatalf("append second: %v", err)
	}
	got, err := db.GetPassLog(rowID, "layers")
	if err != nil {
		t.Fatalf("get pass log: %v", err)
	}
	if !strings.Contains(got.Log, "first invocation") || !strings.Contains(got.Log, "boom") {
		t.Fatalf("log lost chunks, got %q", got.Log)
	}
	if got.Truncated {
		t.Fatal("small log must not be marked truncated")
	}

	// Passes are isolated by name.
	if err := db.AppendPassLog(rowID, "describe", "diagrams output\n"); err != nil {
		t.Fatalf("append describe: %v", err)
	}
	describe, err := db.GetPassLog(rowID, "describe")
	if err != nil {
		t.Fatalf("get describe log: %v", err)
	}
	if strings.Contains(describe.Log, "first invocation") {
		t.Fatalf("describe log polluted by layers, got %q", describe.Log)
	}

	// Cap: a chunk larger than MaxRawOutputBytes keeps the tail, marks
	// truncated, and stays within the cap plus the marker line.
	huge := strings.Repeat("x", MaxRawOutputBytes) + "\nTAIL\n"
	if err := db.AppendPassLog(rowID, "review", huge); err != nil {
		t.Fatalf("append huge: %v", err)
	}
	review, err := db.GetPassLog(rowID, "review")
	if err != nil {
		t.Fatalf("get review log: %v", err)
	}
	if !review.Truncated {
		t.Fatal("over-cap log must be marked truncated")
	}
	if !strings.HasSuffix(review.Log, "TAIL\n") {
		t.Fatalf("tail must survive the trim, got suffix %q", review.Log[max(0, len(review.Log)-20):])
	}
	if len(review.Log) > MaxRawOutputBytes+len("[log truncated]\n")+16 {
		t.Fatalf("log exceeds cap: %d bytes", len(review.Log))
	}

	// A pass that never logged is ErrNotFound, not an empty log.
	if _, err := db.GetPassLog(rowID, "security"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing pass log: got %v, want ErrNotFound", err)
	}
}
