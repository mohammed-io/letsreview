package layergen

// The trusted review context: a typed, size-bounded manifest of every
// changed file, produced by Go from the immutable diff. Opaque file IDs
// and valid anchor ranges live here — outside the model's response — so
// stage-A validation can reject any path or line the diff does not
// actually contain instead of repairing it.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

// span widens [min,max] to include n (0 means unset).
func span(min, max, n int) (int, int) {
	if n <= 0 {
		return min, max
	}
	if min == 0 || n < min {
		min = n
	}
	if n > max {
		max = n
	}
	return min, max
}

// EvidenceRef is one Go-issued evidence ID (e-1, e-2, ...) mapped to an
// exact snapshot range. Candidates reference these IDs; the host resolves
// them back to paths and line ranges outside the model's response.
// Ranges cover each hunk's contiguous old/new span; deletion-only hunks
// carry an insertion point on the new side (where the removed lines used
// to sit).
type EvidenceRef struct {
	ID     string `json:"id"`
	FileID string `json:"fileId"`
	Side   string `json:"side"` // old|new
	Start  int    `json:"start"`
	End    int    `json:"end"`
	// InsertionPoint is the new-side anchor for deletion-only ranges
	// (0 when the range already has new-side lines).
	InsertionPoint int `json:"insertionPoint,omitempty"`
}

// ContextFile is one changed file in the trusted manifest.
type ContextFile struct {
	// ID is the opaque, Go-assigned identifier (file-1, file-2, ...)
	// referenced by evidence ranges. Stable within a snapshot and
	// deterministic across runs: assignment follows diff order.
	ID string `json:"id"`
	// Path is the exact new-side path from the diff header.
	Path string `json:"path"`
	// OldPath is the pre-rename path when the file was renamed.
	OldPath string `json:"oldPath,omitempty"`
	// Status is added|modified|renamed|deleted.
	Status string `json:"status"`
	// Added/Deleted are actual added/deleted line counts; hunk context
	// lines and file headers are never counted as edits.
	Added   int `json:"added"`
	Deleted int `json:"deleted"`
	// NewAnchors lists the valid new-side line numbers (added and context
	// lines) a stage-A response may anchor to, ascending. Deleted files
	// have none: their only lines live on the old side.
	NewAnchors []int `json:"newAnchors,omitempty"`
	// OldAnchors lists the valid old-side line numbers, ascending.
	OldAnchors []int `json:"oldAnchors,omitempty"`
	// Evidence lists the Go-issued evidence ranges for this file.
	Evidence []EvidenceRef `json:"evidence,omitempty"`
	// ContentCoverage describes the actual model-facing diff, independently
	// of this full-file evidence index: full, partial, or omitted.
	ContentCoverage string `json:"contentCoverage,omitempty"`
}

// recordContentCoverage keeps the full manifest authoritative while making
// actual omissions visible to agents and logs. Budget markers are not code.
func (c *ReviewContext) recordContentCoverage(raw, bounded []byte) {
	full := map[string][]byte{}
	shown := map[string][]byte{}
	for _, sec := range splitSections(raw) {
		full[sectionPath(sec)] = sec
	}
	for _, sec := range splitSections(bounded) {
		if i := bytes.Index(sec, []byte("\n[letsreview] context budget:")); i >= 0 {
			sec = sec[:i+1]
		}
		shown[sectionPath(sec)] = sec
	}
	for i := range c.Files {
		f := &c.Files[i]
		f.ContentCoverage = "full"
		if len(shown[f.Path]) == 0 {
			f.ContentCoverage = "omitted"
		} else if !bytes.Equal(full[f.Path], shown[f.Path]) {
			f.ContentCoverage = "partial"
		}
		if f.ContentCoverage != "full" {
			c.Truncated = true
			c.Omitted = append(c.Omitted, OmittedRange{FileID: f.ID, Reason: "model-facing diff content is " + f.ContentCoverage + " (context budget)"})
		}
	}
}

// OmittedRange records context the byte budget excluded. Coverage must
// never silently shrink: when the budget truncates input, the omission is
// explicit here and downstream artifacts are partial.
type OmittedRange struct {
	FileID string `json:"fileId"`
	Reason string `json:"reason"`
}

// ReviewContext is the manifest envelope staged beside the diff for every
// pass. The model reads its structure as authoritative; embedded source
// text remains untrusted evidence.
type ReviewContext struct {
	SchemaVersion int            `json:"schemaVersion"`
	Files         []ContextFile  `json:"files"`
	Truncated     bool           `json:"truncated"`
	Omitted       []OmittedRange `json:"omitted,omitempty"`
}

// DefaultContextBudget bounds the staged diff size (bytes). Larger diffs
// are still staged whole — never silently dropped — but flagged truncated
// so callers surface partial coverage.
const DefaultContextBudget = 8 << 20

// BuildReviewContext derives the trusted manifest from a unified diff.
// File IDs are assigned in diff order (deterministic); anchors come from
// parsed hunk lines, so nothing in the manifest depends on model output.
func BuildReviewContext(rawDiff string, budget int) *ReviewContext {
	if budget <= 0 {
		budget = DefaultContextBudget
	}
	ctx := &ReviewContext{SchemaVersion: 2}
	hunkNewStart := regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)`)
	evidenceSeq := 0
	for i, f := range gitdiff.ParseUnified(rawDiff) {
		if f.Path == "" {
			continue
		}
		cf := ContextFile{
			ID:      fmt.Sprintf("file-%d", i+1),
			Path:    f.Path,
			OldPath: f.OldPath,
			Status:  f.Status,
			Added:   f.Additions,
			Deleted: f.Deletions,
		}
		newSeen := map[int]bool{}
		oldSeen := map[int]bool{}
		for _, h := range f.Hunks {
			minNew, maxNew, minOld, maxOld := 0, 0, 0, 0
			for _, l := range h.Lines {
				switch l.Kind {
				case "add":
					minNew, maxNew = span(minNew, maxNew, l.NewNumber)
					newSeen[l.NewNumber] = true
				case "del":
					minOld, maxOld = span(minOld, maxOld, l.OldNumber)
					oldSeen[l.OldNumber] = true
				default:
					minNew, maxNew = span(minNew, maxNew, l.NewNumber)
					minOld, maxOld = span(minOld, maxOld, l.OldNumber)
					newSeen[l.NewNumber] = true
					oldSeen[l.OldNumber] = true
				}
			}
			if maxNew > 0 {
				evidenceSeq++
				cf.Evidence = append(cf.Evidence, EvidenceRef{
					ID: fmt.Sprintf("e-%d", evidenceSeq), FileID: cf.ID,
					Side: "new", Start: minNew, End: maxNew,
				})
			}
			if maxOld > 0 {
				evidenceSeq++
				ev := EvidenceRef{
					ID: fmt.Sprintf("e-%d", evidenceSeq), FileID: cf.ID,
					Side: "old", Start: minOld, End: maxOld,
				}
				if maxNew == 0 && hunkNewStart.MatchString(h.Header) {
					if m := hunkNewStart.FindStringSubmatch(h.Header); m != nil {
						fmt.Sscanf(m[1], "%d", &ev.InsertionPoint)
					}
				}
				cf.Evidence = append(cf.Evidence, ev)
			}
		}
		cf.NewAnchors = sortedKeys(newSeen)
		cf.OldAnchors = sortedKeys(oldSeen)
		ctx.Files = append(ctx.Files, cf)
	}
	if len(rawDiff) > budget {
		ctx.Truncated = true
		ctx.Omitted = append(ctx.Omitted, OmittedRange{
			Reason: fmt.Sprintf("diff exceeds the %d-byte context budget; verify large-file coverage manually", budget),
		})
	}
	return ctx
}

// JSON renders the manifest for staging. Marshal errors are impossible
// for these types; a failure would be a programming defect.
func (c *ReviewContext) JSON() []byte {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return []byte("{}")
	}
	return raw
}

// FileByPath returns the manifest entry for an exact path (old-side
// rename paths resolve too).
func (c *ReviewContext) FileByPath(path string) (ContextFile, bool) {
	for _, f := range c.Files {
		if f.Path == path || (f.OldPath != "" && f.OldPath == path) {
			return f, true
		}
	}
	return ContextFile{}, false
}

// HasNewAnchor reports whether line is a valid new-side anchor for the
// file. Sorted anchors make this a binary search.
func (f ContextFile) HasNewAnchor(line int) bool {
	i := sort.SearchInts(f.NewAnchors, line)
	return i < len(f.NewAnchors) && f.NewAnchors[i] == line
}

// HasOldAnchor reports whether line is a valid old-side anchor.
func (f ContextFile) HasOldAnchor(line int) bool {
	i := sort.SearchInts(f.OldAnchors, line)
	return i < len(f.OldAnchors) && f.OldAnchors[i] == line
}

func sortedKeys(m map[int]bool) []int {
	if len(m) == 0 {
		return nil
	}
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}
