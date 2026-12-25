// Package sandbox owns pipeline run isolation: the per-run workspace
// holding the staged review inputs plus the single agent-writable result
// file.
//
// A Sandbox is one folder-backed run workspace: inputs/ carries the only
// review bytes the agent may read, output/ is the only place it may
// write, and output/result.jsonl is the append-only WAL the agent reports
// rows through. Bootstrap is the single lifecycle owner — it creates the
// 0700 directories, stages the 0600 inputs, and pre-creates the empty
// 0600 result file — so callers never assemble the tree by hand.
//
// The package boundary is the seam a future docker-isolated implementation
// plugs into: layergen stages exclusively through Bootstrap/StageInput and
// never touches the tree layout directly. Name validation (traversal and
// control-character rejection) lives here, with the same semantics as the
// staging funnel historically enforced.
package sandbox

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ResultFilename is the WAL file name inside the output directory: the
// only agent-writable path in the run workspace.
const ResultFilename = "result.jsonl"

// Sandbox is one folder-backed pipeline run workspace.
type Sandbox struct {
	// Dir is the private per-run root; Close removes the whole tree.
	Dir string
	// InputsDir holds the staged agent-facing inputs (0600 files).
	InputsDir string
	// OutputDir is the only agent-writable directory.
	OutputDir string
	// ResultPath is the pre-created empty WAL file (output/result.jsonl).
	ResultPath string
}

// Bootstrap creates a private per-run workspace: 0700 run/inputs/output
// directories, the inputs map staged as 0600 files under inputs/, and an
// empty 0600 result file at output/result.jsonl. Keys are plain relative
// filenames validated like StageFile; nested paths (e.g. documents trees)
// are staged separately after bootstrap. Any failure removes the run
// directory before returning.
//
// A nil inputs map bootstraps the bare workspace: dirs plus the empty
// result file, ready for StageInput calls.
func Bootstrap(inputs map[string][]byte) (*Sandbox, error) {
	dir, err := os.MkdirTemp("", "letsreview-run-")
	if err != nil {
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	// MkdirTemp is already private, but enforce 0700 explicitly so the
	// workspace never depends on the process umask.
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("create run dir: %w", err)
	}
	sb := &Sandbox{
		Dir:       dir,
		InputsDir: filepath.Join(dir, "inputs"),
		OutputDir: filepath.Join(dir, "output"),
	}
	sb.ResultPath = filepath.Join(sb.OutputDir, ResultFilename)
	for _, sub := range []string{sb.InputsDir, sb.OutputDir} {
		if err := os.Mkdir(sub, 0o700); err != nil {
			sb.Close()
			return nil, fmt.Errorf("create run %s dir: %w", filepath.Base(sub), err)
		}
		if err := os.Chmod(sub, 0o700); err != nil {
			sb.Close()
			return nil, fmt.Errorf("create run %s dir: %w", filepath.Base(sub), err)
		}
	}
	slog.Debug("sandbox: workspace created", "dir", sb.Dir, "inputs", len(inputs))
	// Sorted for deterministic staging (and deterministic errors when
	// several names are invalid).
	names := make([]string, 0, len(inputs))
	for name := range inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, err := sb.StageInput(name, inputs[name]); err != nil {
			sb.Close()
			return nil, err
		}
	}
	if err := os.WriteFile(sb.ResultPath, []byte{}, 0o600); err != nil {
		sb.Close()
		return nil, fmt.Errorf("create result file: %w", err)
	}
	if err := os.Chmod(sb.ResultPath, 0o600); err != nil {
		sb.Close()
		return nil, fmt.Errorf("create result file: %w", err)
	}
	slog.Debug("sandbox: result file pre-created", "path", sb.ResultPath)
	return sb, nil
}

// StageInput stages one agent-facing input into the sandbox inputs
// directory and returns its path.
func (s *Sandbox) StageInput(name string, data []byte) (string, error) {
	return StageFile(s.InputsDir, name, data)
}

// Close removes the whole run workspace.
func (s *Sandbox) Close() error {
	slog.Debug("sandbox: removing workspace", "dir", s.Dir)
	return os.RemoveAll(s.Dir)
}

// StageFile writes one agent-facing input into dir with 0600 permissions.
// Names must be plain relative filenames: path separators, "..", and
// control characters are rejected so a hostile name cannot escape the
// staged directory or smuggle terminal escapes into displayed paths.
func StageFile(dir, name string, data []byte) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') || strings.ContainsRune(name, os.PathSeparator) {
		return "", fmt.Errorf("staged file name must be a plain relative name, got %q", name)
	}
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return "", fmt.Errorf("staged file name must not traverse directories, got %q", name)
	}
	if err := RejectControlChars(name); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if !WithinPath(dir, path) {
		return "", fmt.Errorf("staged path %q escapes the run directory", name)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	// The staged tree is created by us and must contain only regular
	// files: a symlink here would hand the agent a path outside the
	// staged inputs.
	st, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("stage %s: %w", name, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", fmt.Errorf("staged %s is not a regular file", name)
	}
	slog.Debug("sandbox: staged input", "path", path, "bytes", len(data))
	return path, nil
}

// RejectControlChars refuses control characters (and the Unicode bidi
// overrides that can visually reorder paths) in displayed/staged paths.
func RejectControlChars(s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x202e || r == 0x202d {
			return fmt.Errorf("path %q contains control characters", s)
		}
	}
	return nil
}

// WithinPath reports whether path is root or lies under root, after both
// are made absolute and cleaned. Symlink resolution is the caller's job;
// staging never creates symlinks, and reads outside the staged root are
// denied by the OS profile regardless of what a symlink points at.
func WithinPath(root, path string) bool {
	absRoot, err1 := filepath.Abs(root)
	absPath, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return false
	}
	if absRoot == absPath {
		return true
	}
	return strings.HasPrefix(absPath, absRoot+string(os.PathSeparator))
}
