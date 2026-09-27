package server

import (
	"context"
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
	"github.com/mohammed-io/letsreview/internal/store"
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
func (s *Server) stackFor(ctx context.Context, projectID string) (*changestack.Stack, string, error) {
	project, ok := s.project(projectID)
	if !ok {
		return nil, "", errors.New("project not found")
	}

	req := s.diffRequest()
	req.RepoPath = project.RepoPath
	raw, err := gitdiff.Raw(ctx, req)
	if err != nil {
		return nil, "", err
	}
	content := s.stackContentFor(projectID)
	revision := content.revision(raw)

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
	if len(content.layers) > 0 {
		// DB content (or a legacy file read to bytes) only exists once the
		// layers pass finished; before that, build the stack without
		// layers instead of failing the request.
		layers, err = changestack.LoadLayersJSONReader(string(content.layers))
		if err != nil {
			return nil, "", err
		}
	}
	var findings *changestack.FindingsJSON
	if len(content.findings) > 0 {
		findings, err = changestack.LoadFindingsJSONReader(string(content.findings))
		if err != nil {
			return nil, "", err
		}
	} else {
		findings = &changestack.FindingsJSON{}
	}

	meta := changestack.RepoMeta{
		Repo:    project.Repo,
		Branch:  gitdiff.Branch(ctx, project.RepoPath),
		BaseRef: s.baseRef,
	}
	if paths := changestack.DiffPaths(raw); len(paths) > 0 {
		meta.Ignored = gitdiff.CheckIgnore(ctx, project.RepoPath, paths)
	}
	stack := changestack.Build(raw, layers, findings, meta)
	// Until layering lands for the current diff, ungrouped files read as
	// the whole change ("All changes"), not leftovers ("Additional
	// changes") of a grouping from a previous run.
	if layers != nil && !content.layersReady(s, projectID, layergen.HashDiff(raw)) {
		retitlePendingCatchAll(stack)
	}

	s.stackMu.Lock()
	s.stackCache[projectID] = &stackCacheEntry{revision: revision, diffHash: layergen.HashDiff(raw), stack: stack}
	s.stackMu.Unlock()
	return stack, revision, nil
}

// stackContent is the artifact content serving one project's change
// stack: DB-stored run content (QALAMIO-54) when any run carries it,
// otherwise the legacy file layout (startup replay flags, then the
// pre-DB shared artifact directory). Layers and findings resolve
// independently so a partial run (layers done, a later pass failed)
// still serves what exists.
type stackContent struct {
	layers   []byte
	findings []byte
	// dbLayers marks store-served layers: freshness then compares the
	// run row's diff hash instead of the on-disk snapshot.
	dbLayers    bool
	runDiffHash string
	// legacy paths (diagnostics + the legacy readiness check).
	legacyLayersPath   string
	legacyFindingsPath string
}

// stackContentFor resolves the newest content for a project. DB wins per
// document; the legacy fallbacks are the startup replay flags, then the
// pre-DB shared artifact directory.
func (s *Server) stackContentFor(projectID string) stackContent {
	c := stackContent{}
	if run, bs, err := s.store.db.LatestRunArtifact(projectID, store.ArtifactLayers); err == nil {
		c.layers, c.dbLayers, c.runDiffHash = bs, true, run.DiffHash
	}
	if _, bs, err := s.store.db.LatestRunArtifact(projectID, store.ArtifactFindings); err == nil {
		c.findings = bs
	}
	if len(c.layers) == 0 {
		c.layers, c.legacyLayersPath = readLegacyLayers(s, projectID)
	}
	if len(c.findings) == 0 {
		c.findings, c.legacyFindingsPath = readLegacyFindings(s, projectID)
	}
	return c
}

func readLegacyLayers(s *Server, projectID string) ([]byte, string) {
	if s.layersJSONPath != "" && fileExists(s.layersJSONPath) {
		if bs, err := os.ReadFile(s.layersJSONPath); err == nil {
			return bs, s.layersJSONPath
		}
	}
	if dir, ok := s.stackArtifactDir(projectID); ok {
		p := filepath.Join(dir, "layers-output.json")
		if bs, err := os.ReadFile(p); err == nil {
			return bs, p
		}
	}
	return nil, ""
}

func readLegacyFindings(s *Server, projectID string) ([]byte, string) {
	if s.findingsJSONPath != "" && fileExists(s.findingsJSONPath) {
		if bs, err := os.ReadFile(s.findingsJSONPath); err == nil {
			return bs, s.findingsJSONPath
		}
	}
	if dir, ok := s.stackArtifactDir(projectID); ok {
		p := filepath.Join(dir, "findings-output.json")
		if bs, err := os.ReadFile(p); err == nil {
			return bs, p
		}
	}
	return nil, ""
}

// revision fingerprints the diff plus the live artifact bytes — one
// scheme for both sources, so a DB rewrite or a legacy file change
// invalidates the cached stack the same way.
func (c stackContent) revision(raw string) string {
	return changestack.RevisionContent(raw, c.layers, c.findings)
}

// layersReady reports whether the layers content describes the current
// diff: a DB run matches by its recorded diff hash; a legacy file keeps
// the snapshot-based check.
func (c stackContent) layersReady(s *Server, projectID, diffHash string) bool {
	if c.dbLayers {
		return c.runDiffHash != "" && c.runDiffHash == diffHash
	}
	return s.layersReadyFor(projectID, c.legacyLayersPath, diffHash)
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
func (s *Server) currentDiffHash(ctx context.Context, projectID string) (string, bool) {
	if _, _, err := s.stackFor(ctx, projectID); err != nil {
		return "", false
	}
	s.stackMu.Lock()
	entry, ok := s.stackCache[projectID]
	s.stackMu.Unlock()
	if !ok {
		return "", false
	}
	if project, ok := s.project(projectID); ok {
		s.refreshBranchOnDiffChange(ctx, projectID, project.RepoPath, entry.diffHash)
	}
	return entry.diffHash, true
}

func (s *Server) projectStackOverview(w http.ResponseWriter, r *http.Request) {
	s.stackOverviewFor(w, r, r.PathValue("projectID"))
}

func (s *Server) stackOverviewFor(w http.ResponseWriter, r *http.Request, projectID string) {
	stack, _, err := s.stackFor(r.Context(), projectID)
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
	_, revision, err := s.stackFor(r.Context(), projectID)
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
	stack, _, err := s.stackFor(r.Context(), projectID)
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
	stack, _, err := s.stackFor(r.Context(), projectID)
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
	stack, _, err := s.stackFor(r.Context(), projectID)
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
	stack, _, err := s.stackFor(r.Context(), projectID)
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
