package layergen

// Per-hunk change summaries ("digests") for the describe pass. The grouping
// model sees only the file index (paths and counts), which is enough to
// group but not to describe: this module attaches a compact, bounded sketch
// of every hunk — new-file line range plus the changed lines — so the
// describe pass can summarize each change part in place, with an attention
// severity for the human reviewer. Unknown files fail the pass; anything
// else wrong with a supplementary summary drops that summary with a
// progress note instead of failing the run.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

// Hunk sketch caps: the sketch rides inline in the layering prompt, so it
// must stay ingestible on branch-wide diffs. Content beyond the caps is
// marked in place, never silently dropped.
const (
	maxSketchLinesPerHunk = 10
	maxSketchHunksPerFile = 12
	maxSketchLineLen      = 240
)

// Hunk summary output caps.
const (
	maxHunkSummariesPerFile = 10
	maxHunkSummaryLen       = 500
)

// HunkSummaryIn is one model-written change summary anchored to a new-file
// line range. A hunk carries as many entries as it has distinct concepts; a
// single-line change anchors as [X, X].
type HunkSummaryIn struct {
	Lines    [2]int `json:"lines"`
	Severity string `json:"severity"` // high|medium|low attention-worthiness
	Text     string `json:"text"`
}

var hunkNewStartRe = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)`)

// truncateRunes shortens s to n runes for prompt budgeting.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// quoteJSON renders s as a JSON string; encoding failures are impossible
// for a string and fall back to an empty one.
func quoteJSON(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(raw)
}

// hasSketch reports whether a file gets a hunk sketch: generated and
// lockfile sections carry none, and neither do ignorable noise files
// (logs, dumps, tool snapshots) — sketching them wastes prompt budget and
// attracts digests on noise instead of source.
func hasSketch(mf ManifestFile) bool {
	if mf.Hints.IsGenerated || mf.Hints.IsLockfile {
		return false
	}
	return !changestack.MaybeGitIgnored(mf.Path)
}

// hunkSketchJSON renders the per-file hunk sketches the layering pass
// summarizes from: file id, then per hunk the new-file line range and the
// changed lines (+ added / - removed, truncated). Derived from the bounded
// model-facing diff, so prompt size stays within the diff budget.
// Sketches exist only for summarizable files (see hasSketch) — anything
// else carries an empty list and must get no summaries.
func hunkSketchJSON(bounded string, m DiffManifest) []byte {
	byPath := make(map[string]ManifestFile, len(m.Files))
	for _, mf := range m.Files {
		byPath[mf.Path] = mf
	}
	var b bytes.Buffer
	b.WriteString("[")
	first := true
	for _, f := range gitdiff.ParseUnified(bounded) {
		if f.Path == "" {
			continue
		}
		mf, ok := byPath[f.Path]
		if !ok {
			continue
		}
		if !first {
			b.WriteString(",")
		}
		first = false
		fmt.Fprintf(&b, `{"id":%s,"hunks":[`, quoteJSON(mf.ID))
		if !hasSketch(mf) {
			b.WriteString("]}")
			continue
		}
		cut := false
		for hi, h := range f.Hunks {
			if hi >= maxSketchHunksPerFile {
				fmt.Fprintf(&b, `],"moreHunks":%d}`, len(f.Hunks)-hi)
				cut = true
				break
			}
			if hi > 0 {
				b.WriteString(",")
			}
			lo, hiLine := hunkNewRange(h)
			fmt.Fprintf(&b, `{"range":[%d,%d],"lines":[`, lo, hiLine)
			changed, total := 0, 0
			for _, l := range h.Lines {
				if l.Kind != "add" && l.Kind != "del" {
					continue
				}
				total++
				if changed >= maxSketchLinesPerHunk {
					continue
				}
				if changed > 0 {
					b.WriteString(",")
				}
				mark := "+"
				if l.Kind == "del" {
					mark = "-"
				}
				b.WriteString(quoteJSON(mark + truncateRunes(strings.TrimRight(l.Text, "\n"), maxSketchLineLen)))
				changed++
			}
			b.WriteString("]")
			if total > changed {
				fmt.Fprintf(&b, `,"moreLines":%d`, total-changed)
			}
			b.WriteString("}")
		}
		if !cut {
			b.WriteString("]}")
		}
	}
	b.WriteString("]")
	return b.Bytes()
}

// hunkNewRange returns the hunk's new-file line span. Deletion-only hunks
// collapse to the insertion point parsed from the @@ header.
func hunkNewRange(h gitdiff.Hunk) (int, int) {
	lo, hi := 0, 0
	for _, l := range h.Lines {
		if l.Kind == "del" || l.NewNumber <= 0 {
			continue
		}
		if lo == 0 || l.NewNumber < lo {
			lo = l.NewNumber
		}
		if l.NewNumber > hi {
			hi = l.NewNumber
		}
	}
	if hi > 0 {
		return lo, hi
	}
	if m := hunkNewStartRe.FindStringSubmatch(h.Header); m != nil {
		var pt int
		fmt.Sscanf(m[1], "%d", &pt)
		if pt > 0 {
			return pt, pt
		}
	}
	return 0, 0
}

// sanitizeFileSummaries validates per-file prose against the manifest.
// Unknown file IDs fail the pass; anything else wrong with a supplementary
// summary — bad severity, empty or oversized text, out-of-range lines,
// overflow past the per-file cap — drops that summary with a progress note
// instead of failing the run. Notes carry the pass name.
func sanitizeFileSummaries(m DiffManifest, files []GroupingFile, pass string, note func(string)) error {
	spans := make(map[string][2]int, len(m.Files))
	for _, mf := range m.Files {
		spans[mf.ID] = manifestNewSpan(mf)
	}
	keptTotal, droppedTotal := 0, 0
	for i := range files {
		f := &files[i]
		if len(f.Summaries) == 0 {
			continue
		}
		span, ok := spans[f.ID]
		if !ok {
			return fmt.Errorf("%s: summaries reference unknown file id %q", pass, f.ID)
		}
		kept := f.Summaries[:0]
		for _, s := range f.Summaries {
			if reason := dropReason(s, span); reason != "" {
				note(fmt.Sprintf("%s: dropping hunk summary for %s (%s)", pass, f.ID, reason))
				droppedTotal++
				continue
			}
			kept = append(kept, s)
			keptTotal++
		}
		if len(kept) > maxHunkSummariesPerFile {
			before := len(kept)
			note(fmt.Sprintf("%s: keeping %d of %d hunk summaries for %s", pass, maxHunkSummariesPerFile, before, f.ID))
			kept = kept[:maxHunkSummariesPerFile]
			keptTotal -= before - maxHunkSummariesPerFile
		}
		f.Summaries = kept
	}
	if keptTotal == 0 && droppedTotal > 0 {
		return fmt.Errorf("%s: all %d hunk summaries were unusable (line ranges outside the diff manifest) — model output does not match the staged diff", pass, droppedTotal)
	}
	// Coverage visibility: how many summarizable files actually got
	// digests. Not a failure — the model budgets a huge diff — but the
	// reviewer should know when most files went undescribed.
	coveredIDs := make(map[string]bool)
	for _, f := range files {
		if len(f.Summaries) > 0 {
			coveredIDs[f.ID] = true
		}
	}
	sketched, covered := 0, 0
	for _, mf := range m.Files {
		if !hasSketch(mf) || len(mf.NewAnchors) == 0 {
			continue
		}
		sketched++
		if coveredIDs[mf.ID] {
			covered++
		}
	}
	note(fmt.Sprintf("%s: %d of %d summarizable files carry hunk summaries", pass, covered, sketched))
	return nil
}

// manifestNewSpan returns the file's new-side line span from the manifest
// anchors (ascending); [0,0] when the file has no new-side lines.
func manifestNewSpan(mf ManifestFile) [2]int {
	if len(mf.NewAnchors) == 0 {
		return [2]int{0, 0}
	}
	return [2]int{mf.NewAnchors[0], mf.NewAnchors[len(mf.NewAnchors)-1]}
}

// dropReason reports why a hunk summary is unusable, or "" to keep it.
func dropReason(s HunkSummaryIn, span [2]int) string {
	switch s.Severity {
	case "high", "medium", "low":
	default:
		return fmt.Sprintf("bad severity %q", s.Severity)
	}
	if strings.TrimSpace(s.Text) == "" {
		return "empty text"
	}
	if len([]rune(s.Text)) > maxHunkSummaryLen {
		return "text over budget"
	}
	if span == ([2]int{0, 0}) {
		return "file has no new-side lines"
	}
	if s.Lines[0] < 1 || s.Lines[1] < s.Lines[0] || s.Lines[0] < span[0] || s.Lines[1] > span[1] {
		return fmt.Sprintf("lines %v outside new-side span %v", s.Lines, span)
	}
	return ""
}
