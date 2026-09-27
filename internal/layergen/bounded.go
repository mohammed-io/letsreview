package layergen

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// The primary reviewer reads the staged diff file directly. A repository-wide
// scope (a branch reviewed against main) can reach megabytes — far past what
// the configured fast model can ingest — and an overfed model answers in
// prose instead of JSON, failing the pass. boundDiff caps the model-facing
// diff: a total byte budget and a per-file section budget, cut at line
// boundaries, with every elision marked in place so the pass knows its
// supplied scope is partial. The manifest is built from the full diff and
// stays authoritative for file identity, counts, and metadata.

const (
	// maxDiffBytes bounds the model-facing diff. Tuned for the fast tier:
	// large enough for the overwhelming majority of working-tree reviews,
	// small enough that the model reads all of it.
	maxDiffBytes = 512 << 10 // 512 KiB
	// maxDiffFileBytes bounds one file's section before truncation.
	maxDiffFileBytes = 64 << 10 // 64 KiB
)

var diffSectionRe = regexp.MustCompile(`(?m)^diff --git `)

// boundDiff returns raw within the given budgets. Sections that fit are kept
// verbatim in order. When over budget, source gets space before generated
// artifacts, and every section is capped so one large file cannot consume
// the entire budget. Output keeps diff order; omissions are explicit.
// Every elision carries the [letsreview] prefix so it is greppable in the
// prompt context. Under budget the input is returned unchanged.
func boundDiff(raw []byte, totalBudget, fileBudget int) []byte {
	if totalBudget <= 0 || len(raw) <= totalBudget {
		return raw
	}
	sections := splitSections(raw)
	kept := make([][]byte, len(sections))
	used := 0
	for _, artifacts := range []bool{false, true} {
		for i, sec := range sections {
			path := sectionPath(sec)
			hints := classifyFile(path)
			artifact := hints.IsGenerated || hints.IsLockfile || changestack.MaybeGitIgnored(path)
			if artifact != artifacts {
				continue
			}
			allowance := totalBudget - used
			if fileBudget > 0 && fileBudget < allowance {
				allowance = fileBudget
			}
			if allowance <= 0 {
				continue
			}
			if len(sec) <= allowance {
				kept[i] = sec
			} else {
				part := cutAtLineBoundary(sec, allowance)
				if len(part) >= minKeptBytes {
					kept[i] = part
				}
			}
			used += len(kept[i])
		}
	}
	var b bytes.Buffer
	for i, sec := range sections {
		path := sectionPath(sec)
		if len(kept[i]) == 0 {
			b.WriteString(omitMarker(path, len(sec)))
			continue
		}
		b.Write(kept[i])
		if len(kept[i]) < len(sec) {
			fmt.Fprintf(&b, "[letsreview] context budget: %s truncated — first %d of %d bytes shown; manifest.json holds the full file metadata\n", path, len(kept[i]), len(sec))
		}
	}
	return b.Bytes()
}

// minKeptBytes is the smallest truncation worth showing; below it the file
// is omitted entirely rather than presented as a uselessly short stub.
const minKeptBytes = 256

// splitSections splits a unified diff into per-file sections, each starting
// at its "diff --git" header. Text before the first header (none in
// practice) becomes its own leading section.
func splitSections(raw []byte) [][]byte {
	idx := diffSectionRe.FindAllIndex(raw, -1)
	if len(idx) == 0 {
		return [][]byte{raw}
	}
	sections := make([][]byte, 0, len(idx)+1)
	if idx[0][0] > 0 {
		sections = append(sections, raw[:idx[0][0]])
	}
	for i, at := range idx {
		end := len(raw)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		sections = append(sections, raw[at[0]:end])
	}
	return sections
}

// sectionPath extracts the new-side path for elision markers: the
// "+++ b/<path>" line for normal sections, the header's b/ side for pure
// renames. It never fails: worst case the marker says "(unknown path)".
func sectionPath(sec []byte) string {
	line := sec
	for i := 0; i < 25; i++ {
		var cur []byte
		j := bytes.IndexByte(line, '\n')
		if j >= 0 {
			cur, line = line[:j], line[j+1:]
		} else {
			cur = line
		}
		if after, ok := bytes.CutPrefix(cur, []byte("+++ b/")); ok {
			p := strings.TrimSpace(string(after))
			if p != "/dev/null" && p != "" {
				return p
			}
		}
		if j < 0 {
			break
		}
	}
	if bytes.HasPrefix(sec, []byte("diff --git ")) {
		if i := bytes.IndexByte(sec, '\n'); i > 0 {
			header := string(sec[:i])
			if j := strings.LastIndex(header, " b/"); j >= 0 {
				return strings.TrimSpace(header[j+3:])
			}
		}
	}
	return "(unknown path)"
}

// cutAtLineBoundary returns at most limit bytes of sec, cut after the last
// complete line that fits. If no newline fits, it returns an empty slice so
// the caller omits the section instead of showing a partial line.
func cutAtLineBoundary(sec []byte, limit int) []byte {
	if limit >= len(sec) {
		return sec
	}
	cut := sec[:limit]
	if i := bytes.LastIndexByte(cut, '\n'); i >= 0 {
		return cut[:i+1]
	}
	return nil
}

func omitMarker(path string, size int) string {
	return fmt.Sprintf("[letsreview] context budget: %s omitted (%d bytes); metadata in manifest.json\n", path, size)
}
