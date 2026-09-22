package layergen

// The trusted review context: a typed, size-bounded manifest of every
// changed file, produced by Go from the immutable diff. Opaque file IDs
// and valid anchor ranges live here — outside the model's response — so
// stage-A validation can reject any path or line the diff does not
// actually contain instead of repairing it.

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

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
	ctx := &ReviewContext{SchemaVersion: 1}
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
			for _, l := range h.Lines {
				switch l.Kind {
				case "add":
					if l.NewNumber > 0 {
						newSeen[l.NewNumber] = true
					}
				case "del":
					if l.OldNumber > 0 {
						oldSeen[l.OldNumber] = true
					}
				default: // context lines anchor on both sides
					if l.NewNumber > 0 {
						newSeen[l.NewNumber] = true
					}
					if l.OldNumber > 0 {
						oldSeen[l.OldNumber] = true
					}
				}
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
