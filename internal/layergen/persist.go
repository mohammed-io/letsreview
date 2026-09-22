package layergen

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// This file persists the review-pipeline state machine next to the reviewed
// repository: <repo>/.git/letsreview/state.json. Inside .git the file never
// shows up in git status (so it cannot join the repo's own diff) and it
// survives server restarts — the UI shows the last recorded per-pass states,
// their harness/model and timings even before any live run exists.
//
// Every state carries the hash of the diff it was generated from. The server
// compares it against the live diff hash to flag served artifacts as "from a
// previous run" instead of presenting stale layers as current.

// ArtifactInfo records one generated artifact, the snapshot run and diff
// it came from. Provenance is stamped at creation: a stale completed file
// is never re-stamped with a newer run's identity.
type ArtifactInfo struct {
	Path     string `json:"path"`
	DiffHash string `json:"diffHash,omitempty"`
	RunID    string `json:"runId,omitempty"`
}

// PersistedState is the on-disk shape of the state machine.
type PersistedState struct {
	UpdatedAt time.Time               `json:"updatedAt"`
	Overall   PassStatus              `json:"overall"`
	Passes    []PassState             `json:"passes"`
	DiffHash  string                  `json:"diffHash,omitempty"`
	RunID     string                  `json:"runId,omitempty"`
	Artifacts map[string]ArtifactInfo `json:"artifacts,omitempty"`
}

// DefaultStatePath is where a repo's pipeline state lives. The state sits
// in git storage so it stays per-repo and invisible to git status; the
// path is resolved through git itself because a linked worktree stores
// .git as a file, not a directory.
func DefaultStatePath(repo string) string {
	return resolveStatePath(repo)
}

// HashDiff fingerprints a rendered diff (sha256, first 16 hex chars).
func HashDiff(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:16]
}

// Status converts the persisted state back into the wire snapshot.
func (s *PersistedState) Status() PipelineStatus {
	return PipelineStatus{
		Overall:   s.Overall,
		Passes:    s.Passes,
		UpdatedAt: s.UpdatedAt,
		DiffHash:  s.DiffHash,
		RunID:     s.RunID,
	}
}

// SavePersistedState writes the state atomically. It is best effort by
// design: without a real .git directory (bare repo placeholder, missing
// repo) persistence is skipped silently rather than failing the pipeline.
func SavePersistedState(path string, state PersistedState) error {
	if path == "" {
		return nil
	}
	if st, err := os.Stat(filepath.Dir(filepath.Dir(path))); err != nil || !st.IsDir() {
		// <repo>/.git missing or not a directory — nowhere honest to persist.
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "state-*.json.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, path)
}

// LoadPersistedState reads a persisted state machine. A missing file is
// reported as an error; callers treat it as "never ran on this repo".
func LoadPersistedState(path string) (*PersistedState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var state PersistedState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// persist snapshots the state machine and writes it to disk. Called after
// every state transition; failures are swallowed on purpose — persistence
// must never break a running review pipeline.
func (p *Pipeline) persist() {
	p.mu.Lock()
	if p.statePath == "" {
		p.mu.Unlock()
		return
	}
	passes := make([]PassState, len(p.passes))
	copy(passes, p.passes)
	state := PersistedState{
		UpdatedAt: time.Now().UTC(),
		Overall:   overallOf(passes),
		Passes:    passes,
		DiffHash:  p.diffHash,
		Artifacts: map[string]ArtifactInfo{},
	}
	persist := func(key, path string) {
		if path == "" {
			return
		}
		state.Artifacts[key] = ArtifactInfo{Path: path, DiffHash: p.diffHash, RunID: p.snapshot.RunID}
	}
	if p.result.LayersPath != "" {
		persist("layers", p.result.LayersPath)
	}
	if p.result.SecurityPath != "" {
		persist("security", p.result.SecurityPath)
	}
	if p.result.ReviewPath != "" {
		persist("review", p.result.ReviewPath)
	}
	if p.result.FindingsPath != "" {
		persist("findings", p.result.FindingsPath)
	}
	state.DiffHash = p.diffHash
	state.RunID = p.snapshot.RunID
	path := p.statePath
	p.mu.Unlock()
	_ = SavePersistedState(path, state)
}
