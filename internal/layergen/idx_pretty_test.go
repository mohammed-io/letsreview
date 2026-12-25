package layergen

import (
	"encoding/json"
	"strings"
	"testing"
)

// The index must be truncation-proof: every file object sits on its own
// line so agent read tools with per-line caps see whole entries.
func TestFileIndexJSONOneObjectPerLine(t *testing.T) {
	raw := fileIndexJSON([]ManifestFile{
		{ID: "file-1", Path: "a.go", Status: "modified", Added: 2, Deleted: 1,
			Diff:  "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,2 +1,3 @@\n-old\n+new\n+more",
			Hunks: []ManifestHunk{{Range: [2]int{1, 3}}}},
		{ID: "file-2", Path: "b.go", Status: "added", Added: 9, Deleted: 0,
			Diff:  "diff --git a/b.go b/b.go\nnew file mode 100644",
			Hunks: []ManifestHunk{{Range: [2]int{1, 9}, TestFile: true}}},
	})
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		t.Fatalf("index must parse as a JSON array: %v", err)
	}
	if len(arr) != 2 {
		t.Fatalf("want 2 entries, got %d", len(arr))
	}
	for i, entry := range arr {
		if strings.Contains(string(entry), "\n") {
			t.Errorf("entry %d must not span lines: %s", i, entry)
		}
		var got struct {
			Diff  string `json:"diff"`
			Hunks []struct {
				Range    []int `json:"range"`
				TestFile *bool `json:"test_file"`
			} `json:"hunks"`
		}
		if err := json.Unmarshal(entry, &got); err != nil {
			t.Fatalf("entry %d: %v", i, err)
		}
		if !strings.HasPrefix(got.Diff, "diff --git ") {
			t.Errorf("entry %d missing content-bearing diff: %q", i, got.Diff)
		}
		if len(got.Hunks) != 1 {
			t.Fatalf("entry %d hunks = %+v, want 1", i, got.Hunks)
		}
		if got.Hunks[0].TestFile == nil {
			t.Fatalf("entry %d hunk must always carry test_file true/false", i)
		}
		if want := i == 1; *got.Hunks[0].TestFile != want {
			t.Errorf("entry %d hunk test_file = %v, want %v", i, *got.Hunks[0].TestFile, want)
		}
	}
	if !strings.Contains(string(raw), `"diff":"diff --git a/a.go b/a.go\n--- a/a.go`) {
		t.Errorf("diff content must be embedded and newline-escaped: %s", raw)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != len(arr)+2 {
		t.Fatalf("want one entry per line plus brackets, got %d lines", len(lines))
	}
	if !strings.HasPrefix(lines[0], "[") || lines[len(lines)-1] != "]" {
		t.Fatalf("missing bracket framing: %q ... %q", lines[0], lines[len(lines)-1])
	}
}
