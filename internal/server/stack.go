package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
)

// The change-stack endpoints serve the view model behind the web UI: an
// overview payload (identity, stats, summary, layer list without diff
// sections), per-layer payloads with full diff sections, the blast-radius
// graph, and a cheap revision counter the UI polls to detect diff changes.
//
// The stack is rebuilt from the live working-tree diff whenever its content
// changes (revision = hash of the raw diff + pipeline JSON file state), so a
// browser polling every 2s only triggers a rebuild when the diff moved.

// Option configures optional Server behaviour.
type Option func(*Server)

// WithLayersJSON points at a review-pipeline layers-output.json file. When
// absent, the whole diff renders as a single "All changes" layer.
func WithLayersJSON(path string) Option {
	return func(s *Server) { s.layersJSONPath = path }
}

// WithFindingsJSON points at a review-pipeline findings-output.json file.
func WithFindingsJSON(path string) Option {
	return func(s *Server) { s.findingsJSONPath = path }
}

// WithBaseRef reviews a branch range (e.g. "main...HEAD") instead of the
// working tree. The same scope applies to the live diff and change stack.
func WithBaseRef(ref string) Option {
	return func(s *Server) { s.baseRef = ref }
}

// diffRequest returns the git scope this server reviews.
func (s *Server) diffRequest() gitdiff.Request {
	if s.baseRef != "" {
		return gitdiff.Request{Mode: gitdiff.ModeRefs, BaseRef: s.baseRef}
	}
	return gitdiff.Request{Mode: gitdiff.ModeWorking}
}

type stackCacheEntry struct {
	revision string
	diffHash string
	stack    *changestack.Stack
}

// stackFor returns the project's stack for the current working tree, using the
// revision-keyed cache when nothing changed.
func (s *Server) stackFor(r *http.Request, projectID string) (*changestack.Stack, string, error) {
	project, ok := s.project(projectID)
	if !ok {
		return nil, "", errors.New("project not found")
	}

	req := s.diffRequest()
	req.RepoPath = project.RepoPath
	raw, err := gitdiff.Raw(r.Context(), req)
	if err != nil {
		return nil, "", err
	}
	// Generated artifacts (server pipeline or CLI into the default dir) win
	// over the startup flags so the UI reflects the latest completed passes.
	layersPath, findingsPath := s.layersJSONPath, s.findingsJSONPath
	if art, ok := s.pipelineArtifact(projectID); ok {
		if art.LayersPath != "" {
			layersPath = art.LayersPath
		}
		if art.FindingsPath != "" {
			findingsPath = art.FindingsPath
		}
	}
	revision := changestack.Revision(raw, layersPath, findingsPath)

	s.stackMu.Lock()
	entry, cached := s.stackCache[projectID]
	s.stackMu.Unlock()
	if cached && entry.revision == revision {
		return entry.stack, revision, nil
	}

	// Serialize builds; re-check the cache once the build lock is held so
	// concurrent pollers reuse the winner's stack.
	s.stackBuildMu.Lock()
	defer s.stackBuildMu.Unlock()
	s.stackMu.Lock()
	entry, cached = s.stackCache[projectID]
	s.stackMu.Unlock()
	if cached && entry.revision == revision {
		return entry.stack, revision, nil
	}

	var layers *changestack.LayersJSON
	if layersPath != "" {
		// A pipeline run publishes its artifact paths up front; the file
		// itself only exists once the layers pass finishes. Before that,
		// build the stack without layers instead of failing the request.
		if fileExists(layersPath) {
			layers, err = changestack.LoadLayersJSON(layersPath)
			if err != nil {
				return nil, "", err
			}
		}
	}
	findings, err := changestack.LoadFindingsJSON(findingsPath)
	if err != nil {
		return nil, "", err
	}

	meta := changestack.RepoMeta{
		Repo:    project.Repo,
		Branch:  gitdiff.Branch(r.Context(), project.RepoPath),
		BaseRef: s.baseRef,
	}
	if paths := changestack.DiffPaths(raw); len(paths) > 0 {
		meta.Ignored = gitdiff.CheckIgnore(r.Context(), project.RepoPath, paths)
	}
	stack := changestack.Build(raw, layers, findings, meta)
	// Until layering lands for the current diff, ungrouped files read as
	// the whole change ("All changes"), not leftovers ("Additional
	// changes") of a grouping from a previous run.
	if layers != nil && !s.layersReadyFor(projectID, layersPath, layergen.HashDiff(raw)) {
		retitlePendingCatchAll(stack)
	}

	s.stackMu.Lock()
	s.stackCache[projectID] = &stackCacheEntry{revision: revision, diffHash: layergen.HashDiff(raw), stack: stack}
	s.stackMu.Unlock()
	return stack, revision, nil
}

// retitlePendingCatchAll renames the "Additional changes" bucket to
// "All changes" while the layers artifact isn't ready: ungrouped files
// are the whole change until layering lands, not leftovers.
func retitlePendingCatchAll(stack *changestack.Stack) {
	for i := range stack.Layers {
		if strings.EqualFold(strings.TrimSpace(stack.Layers[i].Title), "additional changes") {
			stack.Layers[i].Title = "All changes"
			stack.Layers[i].ShortTitle = "All changes"
			stack.Layers[i].Description = "The layering pass hasn't finished, so these files are ungrouped."
		}
	}
}

// applySuggestionRequest is the body of the apply-suggestion endpoint.
type applySuggestionRequest struct {
	FilePath  string `json:"filePath"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Code      string `json:"code"`
}

// projectApplySuggestion writes a suggested change straight into the
// reviewer's working tree: lines [startLine..endLine] (1-based, inclusive) of
// filePath are replaced with Code. Backs the UI's "Apply changes" button on
// suggestion code blocks. The next overview poll rebuilds the stack from the
// changed diff, so the applied edit shows up like any other change (and the
// pipeline card flags the run as stale).
func (s *Server) projectApplySuggestion(w http.ResponseWriter, r *http.Request) {
	project, ok := s.project(r.PathValue("projectID"))
	if !ok {
		http.Error(w, "project not found", http.StatusNotFound)
		return
	}
	var req applySuggestionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request body", http.StatusBadRequest)
		return
	}
	clean := filepath.Clean(req.FilePath)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		http.Error(w, "bad file path", http.StatusBadRequest)
		return
	}
	root := filepath.Clean(project.RepoPath)
	abs := filepath.Join(root, clean)
	if abs == root || !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		http.Error(w, "bad file path", http.StatusBadRequest)
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		http.Error(w, "file not found", http.StatusNotFound)
		return
	}
	start, end := req.StartLine, req.EndLine
	if start < 1 || end < start {
		http.Error(w, "bad line range", http.StatusBadRequest)
		return
	}
	lines := strings.Split(string(data), "\n")
	if start > len(lines) {
		http.Error(w, "start line beyond end of file", http.StatusBadRequest)
		return
	}
	if end > len(lines) {
		end = len(lines)
	}
	var replacement []string
	if code := strings.TrimRight(req.Code, "\n"); code != "" {
		replacement = strings.Split(code, "\n")
	}
	out := append([]string{}, lines[:start-1]...)
	out = append(out, replacement...)
	out = append(out, lines[end:]...)
	if err := os.WriteFile(abs, []byte(strings.Join(out, "\n")), 0o644); err != nil {
		http.Error(w, "write failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// currentDiffHash returns the hash of the live review diff, reusing the
// stack cache so pollers never render the diff twice. Fails (ok=false) when
// the diff cannot be rendered at all (e.g. a clean working tree). A changed
// hash also refreshes the project's branch row, so a branch switch is
// picked up by the UI's polling without a restart.
func (s *Server) currentDiffHash(r *http.Request, projectID string) (string, bool) {
	if _, _, err := s.stackFor(r, projectID); err != nil {
		return "", false
	}
	s.stackMu.Lock()
	entry, ok := s.stackCache[projectID]
	s.stackMu.Unlock()
	if !ok {
		return "", false
	}
	if project, ok := s.project(projectID); ok {
		s.refreshBranchOnDiffChange(r.Context(), projectID, project.RepoPath, entry.diffHash)
	}
	return entry.diffHash, true
}

func (s *Server) projectStackOverview(w http.ResponseWriter, r *http.Request) {
	s.stackOverviewFor(w, r, r.PathValue("projectID"))
}

func (s *Server) stackOverviewFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, stack.Summarized())
}

func (s *Server) projectStackRevision(w http.ResponseWriter, r *http.Request) {
	s.stackRevisionFor(w, r, r.PathValue("projectID"))
}

func (s *Server) stackRevisionFor(w http.ResponseWriter, r *http.Request, projectID string) {
	_, revision, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"revision": revision})
}

func (s *Server) projectStackLayer(w http.ResponseWriter, r *http.Request) {
	s.stackLayerFor(w, r, r.PathValue("projectID"))
}

func (s *Server) projectStackFile(w http.ResponseWriter, r *http.Request) {
	s.stackFileFor(w, r, r.PathValue("projectID"))
}

func (s *Server) projectStackFiles(w http.ResponseWriter, r *http.Request) {
	s.stackFilesFor(w, r, r.PathValue("projectID"))
}

// stackFilesFor serves every changed file WITH its full diff in one
// response. The files view bulk-loads this once on open: the polled
// overview stays summarized (diffs stripped) to keep it small, and files
// must never be fetched one by one. The single-file endpoint remains as a
// fallback for cards that arrive without a diff.
func (s *Server) stackFilesFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	files := make([]changestack.File, 0, 256)
	for i := range stack.Layers {
		files = append(files, stack.Layers[i].Files...)
	}
	writeJSON(w, http.StatusOK, map[string][]changestack.File{"files": files})
}

// stackFileFor serves one file's full diff (sections included) no matter
// which layer holds it — the layer-independent files view fetches this on
// file selection.
func (s *Server) stackFileFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	file, ok := stack.FullFile(r.PathValue("path"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("file not found in this diff"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]changestack.File{"file": file})
}

func (s *Server) stackLayerFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("layer id must be a number"))
		return
	}
	layer, ok := stack.FullLayer(id)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("layer not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]changestack.Layer{"layer": layer})
}

func (s *Server) projectStackBlast(w http.ResponseWriter, r *http.Request) {
	s.stackBlastFor(w, r, r.PathValue("projectID"))
}

func (s *Server) stackBlastFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r, projectID)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stats":            stack.BlastStats,
		"nodes":            stack.BlastNodes,
		"edges":            stack.BlastEdges,
		"securityConcerns": stack.Concerns,
	})
}
