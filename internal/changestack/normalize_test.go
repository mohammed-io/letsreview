package changestack

import (
	"strings"
	"testing"
)

func TestNormalizeFindingLines(t *testing.T) {
	// Two new files: a.rb (3 lines), b.rb (2 lines). Raw document layout
	// (1-based): 1 "diff --git a/a.rb", 2 "+++ b/a.rb", 3 "@@", 4..6 rows,
	// 7 "diff --git a/b.rb", 8 "+++ b/b.rb", 9 "@@", 10..11 rows.
	raw := strings.Join([]string{
		"diff --git a/a.rb b/a.rb",
		"new file mode 100644",
		"+++ b/a.rb",
		"@@ -0,0 +1,3 @@",
		"+alpha",
		"+bravo",
		"+charlie",
		"diff --git a/b.rb b/b.rb",
		"new file mode 100644",
		"+++ b/b.rb",
		"@@ -0,0 +1,2 @@",
		"+delta",
		"+echo",
		"",
	}, "\n")

	tests := []struct {
		name     string
		in       Finding
		wantFile string
		wantLine int
	}{
		{
			name:     "valid per-file anchor kept",
			in:       Finding{File: "a.rb", Line: 2},
			wantFile: "a.rb",
			wantLine: 2,
		},
		{
			name:     "document offset remapped to real hunk row",
			in:       Finding{File: "a.rb", Line: 6}, // raw line 6 = "+bravo" → a.rb:2
			wantFile: "a.rb",
			wantLine: 2,
		},
		{
			name:     "cross-file document offset remapped to owning file",
			in:       Finding{File: "a.rb", Line: 13}, // raw line 13 = "+echo" → b.rb:2
			wantFile: "b.rb",
			wantLine: 2,
		},
		{
			name:     "beyond document clamps to nearest hunk row of claimed file",
			in:       Finding{File: "b.rb", Line: 999},
			wantFile: "b.rb",
			wantLine: 2,
		},
		{
			name:     "unknown file with unmappable line untouched",
			in:       Finding{File: "missing.rb", Line: 500},
			wantFile: "missing.rb",
			wantLine: 500,
		},
		{
			name:     "zero line untouched",
			in:       Finding{File: "a.rb", Line: 0},
			wantFile: "a.rb",
			wantLine: 0,
		},
	}
	findings := make([]Finding, len(tests))
	for i, tc := range tests {
		findings[i] = tc.in
	}
	NormalizeFindingLines(raw, findings)
	for i, tc := range tests {
		if findings[i].File != tc.wantFile || findings[i].Line != tc.wantLine {
			t.Errorf("%s: got (%s, %d), want (%s, %d)",
				tc.name, findings[i].File, findings[i].Line, tc.wantFile, tc.wantLine)
		}
	}
}

func TestNormalizeFindingLinesDeletionAnchors(t *testing.T) {
	// Modified file: raw line 5 is a deletion (old line 2); the deletion row
	// must anchor to its old-file number.
	raw := strings.Join([]string{
		"diff --git a/c.rb b/c.rb",
		"+++ b/c.rb",
		"@@ -1,3 +1,2 @@",
		" keep",
		"-gone",
		" keep2",
		"",
	}, "\n")
	findings := []Finding{{File: "other.rb", Line: 5}}
	NormalizeFindingLines(raw, findings)
	if findings[0].File != "c.rb" || findings[0].Line != 2 {
		t.Errorf("deletion anchor: got (%s, %d), want (c.rb, 2)",
			findings[0].File, findings[0].Line)
	}
}
