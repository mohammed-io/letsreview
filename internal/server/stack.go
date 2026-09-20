package server

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/mohammed-io/letsreview/internal/changestack"
	"github.com/mohammed-io/letsreview/internal/gitdiff"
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
	revision := changestack.Revision(raw, s.layersJSONPath, s.findingsJSONPath)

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
	if s.layersJSONPath != "" {
		layers, err = changestack.LoadLayersJSON(s.layersJSONPath)
		if err != nil {
			return nil, "", err
		}
	}
	findings, err := changestack.LoadFindingsJSON(s.findingsJSONPath)
	if err != nil {
		return nil, "", err
	}

	stack := changestack.Build(raw, layers, findings, changestack.RepoMeta{
		Repo:    project.Repo,
		Branch:  gitdiff.Branch(r.Context(), project.RepoPath),
		BaseRef: s.baseRef,
	})

	s.stackMu.Lock()
	s.stackCache[projectID] = &stackCacheEntry{revision: revision, stack: stack}
	s.stackMu.Unlock()
	return stack, revision, nil
}

func (s *Server) stackOverview(w http.ResponseWriter, r *http.Request) {
	s.stackOverviewFor(w, r, s.defaultProjectID)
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

func (s *Server) stackRevision(w http.ResponseWriter, r *http.Request) {
	s.stackRevisionFor(w, r, s.defaultProjectID)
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

func (s *Server) stackLayer(w http.ResponseWriter, r *http.Request) {
	s.stackLayerFor(w, r, s.defaultProjectID)
}

func (s *Server) projectStackLayer(w http.ResponseWriter, r *http.Request) {
	s.stackLayerFor(w, r, r.PathValue("projectID"))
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

func (s *Server) stackBlast(w http.ResponseWriter, r *http.Request) {
	s.stackBlastFor(w, r, s.defaultProjectID)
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
