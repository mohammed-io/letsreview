package layergen

import (
	"encoding/json"
	"strings"
	"testing"
)

// fixtureDiff is the fixed two-file diff every prompt-quality fixture is
// validated against: one modified file (3 added lines) and one deleted
// file (2 removed lines).
const fixtureDiff = `diff --git a/cmd/app.go b/cmd/app.go
index 111..222 100644
--- a/cmd/app.go
+++ b/cmd/app.go
@@ -1,4 +1,7 @@
 package main
 
+import "os"
+
 func main() {
+	os.Exit(run())
 }
diff --git a/old.go b/old.go
deleted file mode 100644
index 333..000
--- a/old.go
+++ /dev/null
@@ -1,2 +0,0 @@
-func gone() {}
-func alsoGone() {}
`

func fixtureContext(t *testing.T) *ReviewContext {
	t.Helper()
	return BuildReviewContext(fixtureDiff, 0)
}

func TestBuildContextStableIDsAndCounts(t *testing.T) {
	rc := fixtureContext(t)
	if len(rc.Files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(rc.Files))
	}
	app, old := rc.Files[0], rc.Files[1]
	if app.ID != "file-1" || app.Path != "cmd/app.go" || app.Status != "modified" {
		t.Fatalf("file-1 wrong: %+v", app)
	}
	if app.Added != 3 || app.Deleted != 0 {
		t.Fatalf("cmd/app.go counts wrong: +%d/-%d", app.Added, app.Deleted)
	}
	if old.ID != "file-2" || old.Path != "old.go" || old.Status != "deleted" {
		t.Fatalf("file-2 wrong: %+v", old)
	}
	if old.Added != 0 || old.Deleted != 2 {
		t.Fatalf("old.go counts wrong: +%d/-%d", old.Added, old.Deleted)
	}
	// Deterministic: two builds over the same diff are identical.
	again := BuildReviewContext(fixtureDiff, 0)
	if string(rc.JSON()) != string(again.JSON()) {
		t.Fatal("manifest is not deterministic across builds")
	}
	// The staged manifest is valid JSON with the schema version set.
	var probe struct {
		SchemaVersion int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(rc.JSON(), &probe); err != nil {
		t.Fatalf("manifest JSON invalid: %v", err)
	}
	if probe.SchemaVersion != 1 {
		t.Fatalf("schema version = %d", probe.SchemaVersion)
	}
}

func TestBuildContextAnchorsPerSide(t *testing.T) {
	rc := fixtureContext(t)
	app := rc.Files[0]
	// New-side anchors: every line inside the hunk (context + added).
	for _, n := range []int{1, 2, 3, 4, 5, 6, 7} {
		if !app.HasNewAnchor(n) {
			t.Fatalf("cmd/app.go new anchor %d should be valid", n)
		}
	}
	if app.HasNewAnchor(8) || app.HasNewAnchor(999) {
		t.Fatal("lines outside the hunk must not be valid anchors")
	}
	// Deleted files have no new-side anchors at all — the legacy schema
	// has no old-side anchor, so deletion findings must be omitted.
	old := rc.Files[1]
	if len(old.NewAnchors) != 0 {
		t.Fatalf("deleted file must have no new anchors: %v", old.NewAnchors)
	}
	if !old.HasOldAnchor(1) || !old.HasOldAnchor(2) || old.HasOldAnchor(3) {
		t.Fatalf("old-side anchors wrong for the deleted file: %v", old.OldAnchors)
	}
}

func TestBuildContextFileByPath(t *testing.T) {
	rc := fixtureContext(t)
	if _, ok := rc.FileByPath("cmd/app.go"); !ok {
		t.Fatal("exact path should resolve")
	}
	if _, ok := rc.FileByPath("cmd/../cmd/app.go"); ok {
		t.Fatal("non-exact path must not resolve")
	}
	if _, ok := rc.FileByPath("nope.go"); ok {
		t.Fatal("unknown path must not resolve")
	}
}

func TestBuildContextBudgetFlagsTruncationWithoutSilentLoss(t *testing.T) {
	rc := BuildReviewContext(fixtureDiff, 10)
	if !rc.Truncated {
		t.Fatal("small budget must flag truncation")
	}
	// Coverage never silently shrinks: every file is still in the manifest.
	if len(rc.Files) != 2 {
		t.Fatalf("truncation must not drop files: %d", len(rc.Files))
	}
	if len(rc.Omitted) == 0 || !strings.Contains(rc.Omitted[0].Reason, "budget") {
		t.Fatalf("omission must be explicit: %+v", rc.Omitted)
	}
	if BuildReviewContext(fixtureDiff, 0).Truncated {
		t.Fatal("default budget must not flag this small diff")
	}
}
