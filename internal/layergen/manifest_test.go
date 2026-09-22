package layergen

import (
	"strings"
	"testing"
)

func fixtureManifest(t *testing.T) DiffManifest {
	t.Helper()
	m, err := BuildManifest(fixtureDiff)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBuildManifestCountsExcludeContextAndHeaders(t *testing.T) {
	m := fixtureManifest(t)
	if m.Totals.Files != 2 || m.Totals.Added != 3 || m.Totals.Removed != 2 {
		t.Fatalf("totals wrong: %+v", m.Totals)
	}
	app := m.Files[0]
	if app.Added != 3 || app.Deleted != 0 {
		t.Fatalf("cmd/app.go counts include context or headers: +%d/-%d", app.Added, app.Deleted)
	}
	old := m.Files[1]
	if old.Status != "deleted" || old.Added != 0 || old.Deleted != 2 || len(old.NewAnchors) != 0 {
		t.Fatalf("deleted file accounting wrong: %+v", old)
	}
}

func TestBuildManifestStableIDs(t *testing.T) {
	m := fixtureManifest(t)
	if m.Files[0].ID != "file-1" || m.Files[1].ID != "file-2" {
		t.Fatalf("ids not assigned in diff order: %+v", m.Files)
	}
	if _, ok := m.FileByID("file-9"); ok {
		t.Fatal("unknown id must not resolve")
	}
}

func TestBuildManifestRejectsMalformedInput(t *testing.T) {
	if _, err := BuildManifest("   "); err == nil {
		t.Fatal("empty diff must be rejected")
	}
	if _, err := BuildManifest("not a diff at all\njust prose\n"); err == nil {
		t.Fatal("diff with no parseable files must be rejected explicitly, not silently emptied")
	}
}

func TestBuildManifestRenameAndNewFile(t *testing.T) {
	raw := `diff --git a/old_name.go b/new_name.go
similarity index 90%
rename from old_name.go
rename to new_name.go
--- a/old_name.go
+++ b/new_name.go
@@ -1,3 +1,3 @@
 package a
 
-func old() {}
+func neu() {}
diff --git a/brand.go b/brand.go
new file mode 100644
--- /dev/null
+++ b/brand.go
@@ -0,0 +1,1 @@
+package a
`
	m, err := BuildManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 2 {
		t.Fatalf("expected 2 files, got %d", len(m.Files))
	}
	renamed := m.Files[0]
	if renamed.Status != "renamed" || renamed.OldPath != "old_name.go" || renamed.Path != "new_name.go" {
		t.Fatalf("rename not parsed: %+v", renamed)
	}
	if renamed.Added != 1 || renamed.Deleted != 1 {
		t.Fatalf("rename counts wrong: +%d/-%d", renamed.Added, renamed.Deleted)
	}
	added := m.Files[1]
	if added.Status != "added" || added.Added != 1 || added.Deleted != 0 {
		t.Fatalf("new file accounting wrong: %+v", added)
	}
}

func TestBuildManifestPathsContainingSpaces(t *testing.T) {
	raw := `diff --git a/docs/my file.md b/docs/my file.md
--- a/docs/my file.md
+++ b/docs/my file.md
@@ -1,1 +1,2 @@
 hello
+world
`
	m, err := BuildManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.Files[0].Path != "docs/my file.md" || m.Files[0].Added != 1 {
		t.Fatalf("path with space mis-parsed: %+v", m.Files[0])
	}
	// Known parser gap, intentionally documented here rather than papered
	// over: git's quoted-path form ("docs/my \"quoted\" file.md") is not
	// unquoted by ParseUnified yet; until it is, such diffs surface with
	// the quoted bytes verbatim instead of silently losing the file.
}

func TestClassifyFileHints(t *testing.T) {
	cases := []struct {
		path            string
		test, gen, lock bool
	}{
		{"internal/api/handler_test.go", true, false, false},
		{"web/src/app.spec.ts", true, false, false},
		{"go.sum", false, false, true},
		{"package-lock.json", false, false, true},
		{"pkg/pb/api.pb.go", false, true, false},
		{"web/dist/bundle.min.js", false, true, false},
		{".github/workflows/ci.yml", false, false, false},
		{"internal/server/server.go", false, false, false},
	}
	for _, tc := range cases {
		h := classifyFile(tc.path)
		if h.IsTest != tc.test || h.IsGenerated != tc.gen || h.IsLockfile != tc.lock {
			t.Fatalf("classifyFile(%q) = %+v", tc.path, h)
		}
	}
	if h := classifyFile(".github/workflows/ci.yml"); !h.IsHousekeeping {
		t.Fatal(".github paths should be housekeeping")
	}
}

func TestManifestAndContextAgree(t *testing.T) {
	// The validation manifest and the grouping manifest are two
	// projections of the same parsed diff; disagreement would let one
	// validator accept what another rejects.
	m := fixtureManifest(t)
	rc := fixtureContext(t)
	if len(m.Files) != len(rc.Files) {
		t.Fatalf("manifest file counts disagree: %d vs %d", len(m.Files), len(rc.Files))
	}
	for i := range m.Files {
		if m.Files[i].ID != rc.Files[i].ID || m.Files[i].Path != rc.Files[i].Path ||
			m.Files[i].Added != rc.Files[i].Added || m.Files[i].Deleted != rc.Files[i].Deleted {
			t.Fatalf("file %d disagrees between projections: %+v vs %+v", i, m.Files[i], rc.Files[i])
		}
	}
	_ = strings.TrimSpace
}
