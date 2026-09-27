package store

import (
	"errors"
	"testing"
	"time"
)

// TestRunArtifactRoundtrip covers the QALAMIO-54 contract: validated pass
// content stores per (run, kind), a retry's write replaces the document,
// LatestRunArtifact serves the project's newest run that HAS content, and
// deleting the run row (retention prune) deletes its content with it.
func TestRunArtifactRoundtrip(t *testing.T) {
	db := openFile(t, nil)
	defer db.Close()

	projectID, branchID := seedProjectBranch(t, db, t.TempDir(), "main")
	row1 := seedRun(t, db, projectID, branchID, "run-a", time.Now())
	row2 := seedRun(t, db, projectID, branchID, "run-b", time.Now())

	if err := db.SetRunArtifact(row1, ArtifactLayers, []byte(`{"layers":[1]}`)); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRunArtifact(row1, ArtifactFindings, []byte(`{"findings":[1]}`)); err != nil {
		t.Fatal(err)
	}

	// Unknown kinds fail closed.
	if err := db.SetRunArtifact(row1, "diagrams", []byte(`{}`)); err == nil {
		t.Fatal("unknown artifact kind must be rejected")
	}

	got, err := db.GetRunArtifact(row1, ArtifactLayers)
	if err != nil || string(got) != `{"layers":[1]}` {
		t.Fatalf("roundtrip mismatch: %q %v", got, err)
	}
	if _, err := db.GetRunArtifact(row2, ArtifactLayers); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing artifact must be ErrNotFound, got %v", err)
	}

	// A retry's rewrite replaces the stored document.
	if err := db.SetRunArtifact(row1, ArtifactLayers, []byte(`{"layers":[2]}`)); err != nil {
		t.Fatal(err)
	}
	got, _ = db.GetRunArtifact(row1, ArtifactLayers)
	if string(got) != `{"layers":[2]}` {
		t.Fatalf("rewrite must replace content, got %q", got)
	}

	// LatestRunArtifact: only run-a has content so far.
	run, bs, err := db.LatestRunArtifact(projectID, ArtifactLayers)
	if err != nil || run.RunID != "run-a" || string(bs) != `{"layers":[2]}` {
		t.Fatalf("latest layers: %s %q %v", run.RunID, bs, err)
	}

	// A newer run carries findings only; findings resolve to it while
	// layers keep resolving to run-a (per-document independence).
	if err := db.SetRunArtifact(row2, ArtifactFindings, []byte(`{"findings":[2]}`)); err != nil {
		t.Fatal(err)
	}
	run, bs, err = db.LatestRunArtifact(projectID, ArtifactFindings)
	if err != nil || run.RunID != "run-b" || string(bs) != `{"findings":[2]}` {
		t.Fatalf("latest findings: %s %q %v", run.RunID, bs, err)
	}

	// Pruning (run row delete) cascades: content dies with its run.
	if _, err := db.Exec(`DELETE FROM pipeline_runs WHERE id = ?`, row2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetRunArtifact(row2, ArtifactFindings); !errors.Is(err, ErrNotFound) {
		t.Fatalf("content must cascade with its run, got %v", err)
	}
}
