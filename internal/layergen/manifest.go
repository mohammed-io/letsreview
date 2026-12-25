package layergen

// DiffManifest is the Go-computed ground truth for one diff: stable file
// IDs, exact paths/statuses/counts, valid anchor ranges, and display-only
// hints. The model never supplies these facts; grouping output references
// manifest IDs and the host hydrates every deterministic field.

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
)

// FileHints are explicit local classification rules. They affect display
// suggestions only — never coverage, validation, or safety judgments.
type FileHints struct {
	IsTest         bool
	IsGenerated    bool
	IsLockfile     bool
	IsHousekeeping bool
}

// ManifestHunk is one changed hunk of a file: its new-file line range and
// whether the entire hunk is test code (a test file, or a test-only hunk
// inside another file). A hunk that mixes test and non-test changes is not
// marked.
type ManifestHunk struct {
	Range    [2]int
	TestFile bool
}

// ManifestFile is one changed file with its Go-computed facts.
type ManifestFile struct {
	ID      string
	Path    string
	OldPath string
	Status  string
	Added   int
	Deleted int
	// Diff is the verbatim unified diff section for this file, without the
	// trailing newline. The content-bearing index embeds it so the model
	// groups from the actual changes, not identity fields alone.
	Diff       string
	Hunks      []ManifestHunk
	NewAnchors []int
	OldAnchors []int
	Hints      FileHints
}

// ManifestTotals are diff-wide counts derived from the parsed files.
type ManifestTotals struct {
	Files   int
	Added   int
	Removed int
}

// DiffManifest is the complete Go-side accounting for a diff.
type DiffManifest struct {
	SchemaVersion int
	Files         []ManifestFile
	Totals        ManifestTotals
}

// BuildManifest parses a unified diff into the ground-truth manifest.
// Malformed or truncated input is rejected explicitly — a diff that
// parses to zero files fails the run instead of quietly losing files.
// Context lines and file headers never count as edits; only actual
// added/deleted lines do.
func BuildManifest(raw string) (DiffManifest, error) {
	if strings.TrimSpace(raw) == "" {
		return DiffManifest{}, fmt.Errorf("empty diff")
	}
	parsed := gitdiff.ParseUnified(raw)
	if len(parsed) == 0 {
		return DiffManifest{}, fmt.Errorf("no parseable files in diff (malformed or truncated input)")
	}
	m := DiffManifest{SchemaVersion: 1}
	for i, f := range parsed {
		if f.Path == "" {
			continue
		}
		mf := ManifestFile{
			ID:      fmt.Sprintf("file-%d", i+1),
			Path:    f.Path,
			OldPath: f.OldPath,
			Status:  f.Status,
			Added:   f.Additions,
			Deleted: f.Deletions,
			Diff:    strings.TrimRight(f.Raw, "\n"),
			Hints:   classifyFile(f.Path),
		}
		fileIsTest := mf.Hints.IsTest || isTestPath(f.Path)
		for _, h := range f.Hunks {
			lo, hi := hunkNewRange(h)
			mf.Hunks = append(mf.Hunks, ManifestHunk{
				Range:    [2]int{lo, hi},
				TestFile: fileIsTest || hunkIsEntirelyTest(h),
			})
		}
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				switch l.Kind {
				case "add":
					if l.NewNumber > 0 {
						mf.NewAnchors = append(mf.NewAnchors, l.NewNumber)
					}
				case "del":
					if l.OldNumber > 0 {
						mf.OldAnchors = append(mf.OldAnchors, l.OldNumber)
					}
				default:
					if l.NewNumber > 0 {
						mf.NewAnchors = append(mf.NewAnchors, l.NewNumber)
					}
					if l.OldNumber > 0 {
						mf.OldAnchors = append(mf.OldAnchors, l.OldNumber)
					}
				}
			}
		}
		m.Files = append(m.Files, mf)
		m.Totals.Added += mf.Added
		m.Totals.Removed += mf.Deleted
	}
	if len(m.Files) == 0 {
		return DiffManifest{}, fmt.Errorf("no files with paths in diff")
	}
	m.Totals.Files = len(m.Files)
	return m, nil
}

// FileByID resolves a manifest file by its opaque ID.
func (m DiffManifest) FileByID(id string) (ManifestFile, bool) {
	for _, f := range m.Files {
		if f.ID == id {
			return f, true
		}
	}
	return ManifestFile{}, false
}

// classifyFile applies the explicit local hint rules. Deliberately
// conservative: a wrong hint costs a display suggestion, never coverage.
func classifyFile(path string) FileHints {
	base := strings.ToLower(filepath.Base(path))
	segments := strings.Split(filepath.ToSlash(strings.ToLower(path)), "/")

	h := FileHints{}
	switch base {
	case "go.sum", "package-lock.json", "yarn.lock", "pnpm-lock.yaml",
		"bun.lockb", "gemfile.lock", "poetry.lock", "cargo.lock",
		"composer.lock", "flake.lock", "gradle.lockfile":
		h.IsLockfile = true
	}

	for _, seg := range segments {
		switch seg {
		case "__tests__", "testdata":
			h.IsTest = true
		case "__snapshots__", "dist", "vendor":
			h.IsGenerated = true
		}
	}
	switch {
	case strings.HasSuffix(base, "_test.go"),
		strings.HasSuffix(base, "_test.ts"),
		strings.HasSuffix(base, ".test.js"),
		strings.HasSuffix(base, ".test.tsx"),
		strings.HasSuffix(base, ".spec.ts"),
		strings.HasSuffix(base, "_test.py"),
		strings.HasSuffix(base, ".snap"):
		h.IsTest = true
		if strings.HasSuffix(base, ".snap") {
			h.IsGenerated = true
		}
	case strings.HasSuffix(base, ".pb.go"),
		strings.HasSuffix(base, ".gen.go"),
		strings.HasSuffix(base, ".generated.go"),
		strings.HasSuffix(base, "_pb2.py"),
		strings.HasSuffix(base, ".min.js"),
		strings.HasSuffix(base, ".map"):
		h.IsGenerated = true
	}

	if strings.HasPrefix(filepath.ToSlash(path), ".github/") {
		h.IsHousekeeping = true
	}
	switch base {
	case ".gitignore", ".gitattributes", ".editorconfig", ".tool-versions",
		"dockerfile", "makefile", "renovate.json":
		h.IsHousekeeping = true
	}
	return h
}
