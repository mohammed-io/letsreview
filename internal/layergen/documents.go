package layergen

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// stageDocumentation snapshots Git-visible Markdown. Agents never need access
// to the repository itself; symlinks and deleted files are not copied.
func stageDocumentation(repo, inputs string) ([]string, error) {
	if repo == "" {
		return nil, nil
	}
	if err := exec.Command("git", "-C", repo, "rev-parse", "--show-toplevel").Run(); err != nil {
		return nil, nil
	}
	cmd := exec.Command("git", "-C", repo, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.md", "*.MD", "*.Md")
	raw, err := cmd.Output()
	if err != nil {
		// Not a git repository (exit 128): there is no Git-visible
		// documentation to snapshot — skip, the same as an empty repo.
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "not a git repository") {
			return nil, nil
		}
		return nil, fmt.Errorf("list project documentation: %w", err)
	}
	seen := map[string]bool{}
	var paths []string
	for _, name := range strings.Split(string(raw), "\x00") {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if err := rejectControlChars(name); err != nil {
			return nil, err
		}
		if filepath.IsAbs(name) || !withinPath(repo, filepath.Join(repo, name)) {
			return nil, fmt.Errorf("documentation path escapes repository: %q", name)
		}
		src := repo
		regular := true
		parts := strings.Split(filepath.FromSlash(name), string(os.PathSeparator))
		for i, part := range parts {
			src = filepath.Join(src, part)
			info, err := os.Lstat(src)
			if os.IsNotExist(err) {
				regular = false
				break
			}
			if err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 || (i == len(parts)-1 && !info.Mode().IsRegular()) {
				regular = false
				break
			}
		}
		if !regular {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return nil, err
		}
		dst := filepath.Join(inputs, "documents", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		if _, err := stageFile(filepath.Dir(dst), filepath.Base(dst), data); err != nil {
			return nil, err
		}
		paths = append(paths, "inputs/documents/"+filepath.ToSlash(name))
	}
	sort.Strings(paths)
	return paths, nil
}

func renderRunPrompt(runner AgentRunner, st stagedRun, tmpl string, vals map[string]string, readFiles ...string) string {
	files := append([]string(nil), readFiles...)
	codex := false
	switch cfg := innerRunner(runner).(type) {
	case RunnerConfig:
		caps, err := harnessCaps(cfg.Bin)
		codex = err == nil && caps.Name == "codex"
	case *RunnerConfig:
		if cfg != nil {
			caps, err := harnessCaps(cfg.Bin)
			codex = err == nil && caps.Name == "codex"
		}
	}
	for _, path := range st.DocumentPaths {
		if codex {
			path = strings.TrimPrefix(path, "inputs/")
		}
		files = append(files, path)
	}
	return renderPrompt(tmpl, vals, files...)
}

type projectDocument struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

func encodeDocumentation(st stagedRun) ([]byte, error) {
	docs := make([]projectDocument, 0, len(st.DocumentPaths))
	for _, path := range st.DocumentPaths {
		body, err := os.ReadFile(filepath.Join(st.Dir, filepath.FromSlash(path)))
		if err != nil {
			return nil, err
		}
		docs = append(docs, projectDocument{Path: path, Content: string(body)})
	}
	return json.Marshal(docs)
}

func restoreDocumentation(inputs string, raw []byte) ([]string, error) {
	var docs []projectDocument
	if err := json.Unmarshal(raw, &docs); err != nil {
		return nil, err
	}
	var paths []string
	for _, doc := range docs {
		if !strings.HasPrefix(doc.Path, "inputs/documents/") || rejectControlChars(doc.Path) != nil {
			return nil, fmt.Errorf("invalid document snapshot path %q", doc.Path)
		}
		name := strings.TrimPrefix(doc.Path, "inputs/")
		dst := filepath.Join(inputs, filepath.FromSlash(name))
		if !withinPath(filepath.Join(inputs, "documents"), dst) {
			return nil, fmt.Errorf("document snapshot escapes inputs: %q", doc.Path)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		if _, err := stageFile(filepath.Dir(dst), filepath.Base(dst), []byte(doc.Content)); err != nil {
			return nil, err
		}
		paths = append(paths, doc.Path)
	}
	sort.Strings(paths)
	return paths, nil
}
