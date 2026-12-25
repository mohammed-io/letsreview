package server

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/runner"
	"github.com/mohammed-io/letsreview/internal/server/pipeline"
	"github.com/mohammed-io/letsreview/internal/store"
)

// The committed placeholder keeps the server bootable before the first
// `npm run build`; `npm run build` fills web/dist and the next `go build`
// embeds the real SPA bundle.
//
//go:embed all:web/dist
var distFS embed.FS

// publicFS carries files that must exist in the binary even before the web
// bundle is built: the offline demo stack and the placeholder shell.
//
//go:embed all:web/public
var publicFS embed.FS

// Stale-project reaper defaults: CLI processes heartbeat every 10s, so a
// project is dead after ~4 missed beats; sweep often enough that the UI's
// 2s polling never shows a dead project for long.
const (
	defaultStaleAfter    = 45 * time.Second
	defaultSweepInterval = 15 * time.Second
)

type Server struct {
	mux    *http.ServeMux
	store  *Store
	static fs.FS
	// ownsDB is true when this Server opened its own *store.DB (New): the
	// database then closes with the server. Stores handed in via
	// NewWithStore stay owned by their caller.
	ownsDB bool
	// dbPath is the store.Open argument requested via WithDBPath; nil means
	// "no explicit path" and opens an ephemeral in-memory database (the
	// safe default for embedded/test use).
	dbPath *string
	// staleAfter is how long a project survives without a heartbeat; the
	// reaper sweeps every sweepInterval. Both are fields so tests can
	// tighten them.
	staleAfter    time.Duration
	sweepInterval time.Duration
	reaperOnce    sync.Once
	reaperStop    chan struct{}
	reaperDone    sync.Once

	// change-stack config + revision-keyed build cache
	layersJSONPath   string
	findingsJSONPath string
	baseRef          string
	stackMu          sync.Mutex
	stackBuildMu     sync.Mutex
	stackCache       map[string]*stackCacheEntry
	// Runner owns the pipeline run lifecycle: one live pipeline per
	// project, its cancel sets, the run-row writes, retries and
	// shutdown. The host keeps the snapshot/restart reconstruction, SSE
	// fan-out and content caches, wired in as callbacks (see initRunner).
	// pipelineGenOpts templates on-demand pipeline runs (per-pass
	// harness/model); Runner.Start fills RepoPath/BaseRef/OutDir per
	// project.
	pipelineGenOpts layergen.Options
	Runner          *runner.Manager
	// Pipeline reconstructs the pipeline snapshot the UI polls — live
	// pipe, newest run row, or persisted state machine — plus the stale
	// flag and the layers-readiness/legacy-dir checks around it. The run
	// lifecycle stays with Runner; the HTTP handlers in pipeline.go
	// delegate here. Wired in initRunner (deps injected, no import of
	// this package).
	Pipeline *pipeline.Service
	// branchSeen remembers the last diff hash seen per project; a change
	// refreshes the project's branch row so branch switches are picked up
	// by the polled UI without a restart.
	branchMu   sync.Mutex
	branchSeen map[string]string
	// reviewSinks receive submitted reviews (local store is implicit; see
	// ReviewSink).
	reviewSinks []ReviewSink
}

// Store is the server's persistence seam: SQLite via internal/store plus
// the in-process event waiters that give long-poll clients a push path.
// The events table is the replay source across restarts; waiters only
// bridge the gap between polls inside one server process.
type Store struct {
	db      *store.DB
	mu      sync.Mutex
	waiters map[string][]eventWaiter
}

type Project struct {
	ID        string    `json:"id"`
	RepoPath  string    `json:"repoPath"`
	Repo      string    `json:"repo"`
	CreatedAt time.Time `json:"createdAt"`
	LastPing  time.Time `json:"lastPing"`
	// Pinned projects never expire from the stale reaper (MCP-owned
	// projects have no CLI process heartbeating them).
	Pinned bool `json:"pinned"`
}

type Session struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	CreatedAt time.Time         `json:"createdAt"`
	Request   gitdiff.Request   `json:"request"`
	Files     []gitdiff.File    `json:"files"`
	Summary   string            `json:"summary"`
	Stats     map[string]int    `json:"stats"`
	Feedback  []Feedback        `json:"feedback,omitempty"`
	Meta      map[string]string `json:"meta"`
}

type Feedback struct {
	ID         string     `json:"id"`
	SessionID  string     `json:"sessionId"`
	FilePath   string     `json:"filePath"`
	StartLine  int        `json:"startLine"`
	EndLine    int        `json:"endLine"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"createdAt"`
	Resolved   bool       `json:"resolved"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	SentAt     *time.Time `json:"sentAt,omitempty"` // set once the comment was sent to the review agent
}

type SubmittedReview struct {
	SessionID   string         `json:"sessionId"`
	Comments    []AgentComment `json:"comments"`
	SubmittedAt time.Time      `json:"submittedAt"`
	RepoPath    string         `json:"repoPath"`
	Files       []string       `json:"files"`
	Summary     string         `json:"summary"`
}

type AgentComment struct {
	ID         string     `json:"id"`
	FilePath   string     `json:"filePath"`
	StartLine  int        `json:"startLine"`
	EndLine    int        `json:"endLine"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"createdAt"`
	Resolved   bool       `json:"resolved"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
}

// reviewsPath is where the pre-SQLite server persisted submitted reviews.
// The store is the source of truth now; the file is only read once by the
// legacy import on first open of an empty database.
func reviewsPath(repoPath string) string {
	return filepath.Join(repoPath, ".git", "letsreview", "reviews.json")
}

// ReviewRecord is one submitted review as served by GET .../reviews
// (newest first). Records are reconstructed from review_submitted events in
// the store; the struct also parses the legacy reviews.json during import.
type ReviewRecord struct {
	ID           string         `json:"id"`
	SessionID    string         `json:"sessionId"`
	SubmittedAt  time.Time      `json:"submittedAt"`
	DiffHash     string         `json:"diffHash,omitempty"`
	BaseRef      string         `json:"baseRef,omitempty"`
	Branch       string         `json:"branch,omitempty"`
	CommentCount int            `json:"commentCount"`
	Comments     []AgentComment `json:"comments"`
}

type Explanation struct {
	ID        string    `json:"id"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

type ExplanationRequest struct {
	ID        string    `json:"id"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	CreatedAt time.Time `json:"createdAt"`
	Resolved  bool      `json:"resolved"`
}

type ReviewEvent struct {
	Seq                int64               `json:"seq"`
	Type               string              `json:"type"`
	ProjectID          string              `json:"projectID"`
	SessionID          string              `json:"sessionId"`
	CreatedAt          time.Time           `json:"createdAt"`
	Review             *SubmittedReview    `json:"review,omitempty"`
	ExplanationRequest *ExplanationRequest `json:"explanationRequest,omitempty"`
	Explanation        *Explanation        `json:"explanation,omitempty"`
}

type eventWaiter struct {
	afterSeq int64
	ch       chan ReviewEvent
}

// NewStore opens a store for callers without their own database path
// (embedding and tests). Each store gets its own throwaway database file in
// the OS temp directory: it persists for the process lifetime (reviews
// survive across a session's HTTP calls) but never touches the user's
// default database, and concurrent stores in one process stay isolated.
// The `letsreview mcp` command's embedded owner uses NewStoreAtPath to
// share the user's real review database instead.
func NewStore() *Store {
	dir, err := os.MkdirTemp("", "letsreview-store-")
	if err == nil {
		if db, dbErr := store.Open(filepath.Join(dir, "letsreview.db")); dbErr == nil {
			return &Store{db: db, waiters: map[string][]eventWaiter{}}
		}
	}
	// A temp directory or database failed to open: fall back to the
	// ephemeral in-memory store rather than refusing to serve.
	db, err := store.Open(":memory:")
	if err != nil {
		panic(fmt.Sprintf("letsreview: even the in-memory store failed to open: %v", err))
	}
	return &Store{db: db, waiters: map[string][]eventWaiter{}}
}

// NewStoreAtPath opens a Store at an explicit database location. An empty
// path falls through store.Open's own tiers (LETSREVIEW_DB, then the
// default ~/.letsreview/letsreview.db) — the full resolution the `letsreview
// mcp` embedded owner wants. Unlike NewStore, a failed open is an error:
// an explicit path that cannot be opened must surface, not silently
// degrade to throwaway state.
func NewStoreAtPath(path string) (*Store, error) {
	db, err := store.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open review store at %s: %w", path, err)
	}
	return &Store{db: db, waiters: map[string][]eventWaiter{}}, nil
}

// Path reports the database file backing the store (":memory:" never — the
// throwaway and resolved stores are both file-backed). Empty when the
// store was never opened.
func (s *Store) Path() string {
	if s.db == nil {
		return ""
	}
	return s.db.Path()
}

// DefaultStorePath resolves the store's implicit location: LETSREVIEW_DB
// when set, otherwise ~/.letsreview/letsreview.db. Commands that must show
// or pass on a concrete path (the mcp embedded owner) use it instead of
// relying on an empty store.Open argument.
func DefaultStorePath() (string, error) {
	if v := os.Getenv(store.EnvDB); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".letsreview", "letsreview.db"), nil
}

// reviewEventPayload is the JSON stored in events.payload. Review carries
// the wire SubmittedReview unchanged; DiffHash/BaseRef/Branch add the
// provenance the reviews endpoint reconstructs without touching git.
type reviewEventPayload struct {
	Review             *SubmittedReview    `json:"review,omitempty"`
	ExplanationRequest *ExplanationRequest `json:"explanationRequest,omitempty"`
	Explanation        *Explanation        `json:"explanation,omitempty"`
	DiffHash           string              `json:"diffHash,omitempty"`
	BaseRef            string              `json:"baseRef,omitempty"`
	Branch             string              `json:"branch,omitempty"`
}

// PublishReviewEvent persists one review event (the events table replaces
// the old in-memory sequence counter) and wakes in-process waiters so
// long-poll clients observe it immediately. Persistence failures are logged
// and returned as a zero-seq event: the reviewers' flow must not die with
// the log write.
func (s *Store) PublishReviewEvent(event ReviewEvent) ReviewEvent {
	payload, err := json.Marshal(reviewEventPayload{
		Review:             event.Review,
		ExplanationRequest: event.ExplanationRequest,
		Explanation:        event.Explanation,
	})
	if err != nil {
		Log.Error("encode review event", "err", err)
		return event
	}
	seq, err := s.db.PublishEvent(event.Type, event.ProjectID, event.SessionID, payload)
	if err != nil {
		Log.Error("persist review event", "err", err)
		return event
	}
	event.Seq = seq
	event.CreatedAt = time.Now().UTC()
	s.notify(event)
	return event
}

// notify wakes every in-process waiter of the session that waits for a seq
// newer than the published event.
func (s *Store) notify(event ReviewEvent) {
	s.mu.Lock()
	waiters := s.waiters[event.SessionID]
	remaining := make([]eventWaiter, 0, len(waiters))
	for _, waiter := range waiters {
		if event.Seq > waiter.afterSeq {
			select {
			case waiter.ch <- event:
			default:
			}
			close(waiter.ch)
			continue
		}
		remaining = append(remaining, waiter)
	}
	if len(remaining) == 0 {
		delete(s.waiters, event.SessionID)
	} else {
		s.waiters[event.SessionID] = remaining
	}
	s.mu.Unlock()
}

func (s *Store) GetEventsAfter(sessionID string, afterSeq int64) []ReviewEvent {
	rows, err := s.db.ListEventsBySession(sessionID, afterSeq)
	if err != nil {
		Log.Error("list review events", "err", err)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	result := make([]ReviewEvent, 0, len(rows))
	for _, row := range rows {
		result = append(result, decodeStoreEvent(row))
	}
	return result
}

func (s *Store) LastEventSeq() int64 {
	var seq int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq); err != nil {
		return 0
	}
	return seq
}

func (s *Store) WaitForReviewEvent(ctx context.Context, sessionID string, afterSeq int64) (ReviewEvent, bool) {
	if events := s.GetEventsAfter(sessionID, afterSeq); len(events) > 0 {
		return events[0], true
	}

	waiter := eventWaiter{afterSeq: afterSeq, ch: make(chan ReviewEvent, 1)}
	s.mu.Lock()
	s.waiters[sessionID] = append(s.waiters[sessionID], waiter)
	s.mu.Unlock()

	select {
	case event, ok := <-waiter.ch:
		return event, ok
	case <-ctx.Done():
		s.removeWaiter(sessionID, waiter.ch)
		return ReviewEvent{}, false
	}
}

func (s *Store) removeWaiter(sessionID string, ch chan ReviewEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()

	waiters := s.waiters[sessionID]
	next := make([]eventWaiter, 0, len(waiters))
	for _, waiter := range waiters {
		if waiter.ch != ch {
			next = append(next, waiter)
		}
	}
	if len(next) == 0 {
		delete(s.waiters, sessionID)
	} else {
		s.waiters[sessionID] = next
	}
}

// decodeStoreEvent converts a stored event row into the wire shape by
// unpacking its payload. The event type decides which pointer is filled —
// the same types every producer publishes today.
func decodeStoreEvent(row store.ReviewEvent) ReviewEvent {
	var payload reviewEventPayload
	_ = json.Unmarshal(row.Payload, &payload)
	return ReviewEvent{
		Seq:                row.Seq,
		Type:               row.Type,
		ProjectID:          row.ProjectID,
		SessionID:          row.SessionID,
		CreatedAt:          row.CreatedAt,
		Review:             payload.Review,
		ExplanationRequest: payload.ExplanationRequest,
		Explanation:        payload.Explanation,
	}
}

// RegisterProject adds an MCP-owned project. MCP projects have no CLI
// heartbeating them, so they are pinned (projects.state 'pinned'): the
// stale reaper never expires them.
func (s *Store) RegisterProject(project Project) {
	branch := gitdiff.Branch(context.Background(), project.RepoPath)
	id, _, err := s.db.UpsertProject(project.RepoPath, branch, store.ProjectPinned)
	if err != nil {
		Log.Error("register project", "path", project.RepoPath, "err", err)
		return
	}
	if branch != "" {
		if _, err := s.db.UpsertBranch(id, branch); err != nil {
			Log.Error("register branch", "branch", branch, "path", project.RepoPath, "err", err)
		}
	}
}

// ListProjects returns all registered projects, oldest first, including
// stale ones (the HTTP layer filters those out of the UI list). The rowid
// tiebreak keeps same-second registrations in true registration order
// (projects.id is an opaque md5 hex, not an orderable counter).
func (s *Store) ListProjects() []Project {
	rows, err := s.db.Query(`
		SELECT id, path, state, created_at, last_ping
		FROM projects
		ORDER BY created_at, rowid
	`)
	if err != nil {
		Log.Error("list projects", "err", err)
		return nil
	}
	defer rows.Close()

	list := []Project{}
	for rows.Next() {
		var row store.Project
		var created, ping int64
		if err := rows.Scan(&row.ID, &row.Path, &row.State, &created, &ping); err != nil {
			Log.Error("list projects: scan", "err", err)
			return nil
		}
		row.CreatedAt = time.Unix(created, 0).UTC()
		row.LastPing = time.Unix(ping, 0).UTC()
		list = append(list, storeProject(row))
	}
	if err := rows.Err(); err != nil {
		Log.Error("list projects", "err", err)
		return nil
	}
	return list
}

// RemoveProject drops a project and, via the schema's ON DELETE CASCADE,
// every branch, session, run, and review row anchored to it. Reports
// whether the project existed.
func (s *Store) RemoveProject(projectID string) bool {
	res, err := s.db.Exec(`DELETE FROM projects WHERE id = ?`, projectID)
	if err != nil {
		Log.Error("remove project", "project", projectID, "err", err)
		return false
	}
	removed, err := res.RowsAffected()
	if err != nil {
		return false
	}
	return removed > 0
}

func (s *Store) AddExplanation(projectID string, sessionID string, explanation Explanation) {
	_, err := s.db.AddExplanation(store.Explanation{
		ID:        explanation.ID,
		SessionID: sessionID,
		FilePath:  explanation.FilePath,
		StartLine: explanation.StartLine,
		EndLine:   explanation.EndLine,
		Body:      explanation.Body,
		CreatedAt: explanation.CreatedAt,
	})
	if err != nil {
		Log.Error("store explanation", "id", explanation.ID, "err", err)
	}
}

func (s *Store) GetExplanations(projectID string, sessionID string) []Explanation {
	rows, err := s.db.ListExplanations(sessionID)
	if err != nil {
		return nil
	}
	list := make([]Explanation, 0, len(rows))
	for _, row := range rows {
		list = append(list, Explanation{
			ID:        row.ID,
			FilePath:  row.FilePath,
			StartLine: row.StartLine,
			EndLine:   row.EndLine,
			Body:      row.Body,
			CreatedAt: row.CreatedAt,
		})
	}
	return list
}

func (s *Store) GetExplanationRequests(sessionID string) []ExplanationRequest {
	rows, err := s.db.ListExplanationRequests(sessionID)
	if err != nil {
		return nil
	}
	list := make([]ExplanationRequest, 0, len(rows))
	for _, row := range rows {
		list = append(list, ExplanationRequest{
			ID:        row.ID,
			FilePath:  row.FilePath,
			StartLine: row.StartLine,
			EndLine:   row.EndLine,
			CreatedAt: row.CreatedAt,
			Resolved:  row.Resolved,
		})
	}
	return list
}

func (s *Store) FindProjectForSession(sessionID string) string {
	var projectID string
	if err := s.db.QueryRow(`SELECT project_id FROM sessions WHERE id = ?`, sessionID).Scan(&projectID); err != nil {
		return ""
	}
	return projectID
}

// ResolveFeedback marks one human comment resolved. The comment must belong
// to the given project and session; detached history rows (session deleted)
// never match.
func (s *Store) ResolveFeedback(projectID, sessionID, feedbackID string) bool {
	comment, err := s.db.GetComment(feedbackID)
	if err != nil || comment.SessionID != sessionID || comment.ProjectID != projectID {
		return false
	}
	if err := s.db.ResolveComment(feedbackID, time.Time{}); err != nil {
		Log.Error("resolve comment", "feedback", feedbackID, "err", err)
		return false
	}
	return true
}

// storeProject converts a stored project row into the wire shape.
func storeProject(row store.Project) Project {
	return Project{
		ID:        row.ID,
		RepoPath:  row.Path,
		Repo:      filepath.Base(row.Path),
		CreatedAt: row.CreatedAt,
		LastPing:  row.LastPing,
		Pinned:    row.State == store.ProjectPinned,
	}
}

// wireComments converts stored comment rows into the session's feedback
// list, preserving insertion order.
func wireComments(comments []store.Comment) []Feedback {
	out := make([]Feedback, 0, len(comments))
	for _, c := range comments {
		out = append(out, Feedback{
			ID:         c.ID,
			SessionID:  c.SessionID,
			FilePath:   c.FilePath,
			StartLine:  c.StartLine,
			EndLine:    c.EndLine,
			Body:       c.Body,
			CreatedAt:  c.CreatedAt,
			Resolved:   c.Resolved,
			ResolvedAt: c.ResolvedAt,
		})
	}
	return out
}

// wireSession converts a stored session row into the API's Session shape.
// Files re-parse from the stored unified diff, so a session renders
// identically after a restart without duplicating its parse in the store.
func wireSession(row store.Session, repoPath string) Session {
	meta := row.Meta
	if meta == nil {
		meta = map[string]string{}
	}
	statsMap := row.Stats
	if statsMap == nil {
		statsMap = map[string]int{}
	}
	return Session{
		ID:        row.ID,
		Title:     row.Title,
		CreatedAt: row.CreatedAt,
		Request: gitdiff.Request{
			RepoPath: repoPath,
			Mode:     gitdiff.Mode(row.Mode),
			BaseRef:  row.BaseRef,
			HeadRef:  row.HeadRef,
		},
		Files:   gitdiff.ParseUnified(row.Diff),
		Summary: row.Summary,
		Stats:   statsMap,
		Meta:    meta,
	}
}

// New builds a server for repoPath and opens its SQLite store. Without
// WithDBPath the store is an ephemeral in-memory database — the safe choice
// for tests and embedded use. The owning project is registered immediately
// (projects row + current branch), and a legacy reviews.json /
// findings-output.json pair is imported once when the database is empty.
func New(repoPath string, opts ...Option) (*Server, error) {
	static, err := webStaticFS()
	if err != nil {
		return nil, err
	}

	project, err := NewProject(repoPath)
	if err != nil {
		return nil, err
	}

	server := newServer(static)
	for _, opt := range opts {
		opt(server)
	}
	path := ":memory:"
	if server.dbPath != nil {
		path = *server.dbPath
	}
	db, err := store.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open review store: %w", err)
	}
	server.store = &Store{db: db, waiters: map[string][]eventWaiter{}}
	server.ownsDB = true

	// Boot-time repair before anything serves: runs the previous process
	// left 'running' can never finish and would spin the UI forever.
	recoverOrphanRuns(db)

	// Same repair family, one table over: branches merged and deleted
	// upstream lose their rows (and cascaded runs/sessions) at boot; the
	// project row and detached comment history always survive.
	sweepGoneBranchesAtBoot(db)

	// And the run-retention policy (newest 20 per project, plus anything
	// newer than 30 days) right after the sweep.
	pruneRunsAtBoot(db)

	importLegacyRepo(db, project.RepoPath, server.findingsJSONPath)

	if _, err := server.registerProjectRow(context.Background(), project.RepoPath, store.ProjectActive); err != nil {
		db.Close()
		return nil, fmt.Errorf("register project: %w", err)
	}
	server.initRunner()
	server.routes()
	return server, nil
}

// newServer builds the server shell (no store yet); New opens the database,
// NewWithStore receives one.
func newServer(static fs.FS) *Server {
	return &Server{
		mux:           http.NewServeMux(),
		static:        static,
		staleAfter:    defaultStaleAfter,
		sweepInterval: defaultSweepInterval,
		stackCache:    map[string]*stackCacheEntry{},
		branchSeen:    map[string]string{},
		reaperStop:    make(chan struct{}),
	}
}

// initRunner wires the pipeline run manager to this server: store writes,
// retention, project resolution, and the SSE/cache callbacks the run
// lifecycle fans out to. Called once the store exists, before serving.
func (s *Server) initRunner() {
	s.Runner = runner.NewManager(runner.Deps{
		Store: s.store.db,
		Log:   Log,
		Prune: s.pruneRunsForProject,
		Project: func(projectID string) (string, bool) {
			project, ok := s.project(projectID)
			if !ok {
				return "", false
			}
			return project.RepoPath, true
		},
		BaseRef:       s.baseRef,
		DefaultOutDir: defaultPipelineDir,
		// Evict the project's stack cache so the UI picks up a freshly
		// written pass artifact without waiting for the full pipeline.
		OnPassCurrent: func(projectID string) {
			s.stackMu.Lock()
			delete(s.stackCache, projectID)
			s.stackMu.Unlock()
		},
		OnPass: func(projectID string, ps layergen.PassState) {
			if pipe := s.Runner.Live(projectID); pipe != nil {
				s.ssePublishPassIfCurrent(projectID, pipe, ps)
			}
		},
		OnLogAppended: func(projectID string, pass layergen.PassName, fullLog string) {
			s.pipelineEvents().publish(projectID, "log", sseLogPayload{Pass: string(pass), Log: fullLog})
		},
		OnRunDone: func(projectID string, err error) {
			if pipe := s.Runner.Live(projectID); pipe != nil {
				s.ssePublishRunDoneIfCurrent(projectID, pipe, err)
			}
		},
		OnRetryDone: func(projectID string) {
			if pipe := s.Runner.Live(projectID); pipe != nil {
				s.ssePublishRetryDoneIfCurrent(projectID, pipe)
			}
		},
		OnSkipped: s.ssePublishSkippedDone,
	})

	// The snapshot service rides on the same wiring: the runner's live
	// pipes, the store's run rows, the project rows and the live diff
	// hash — everything else it needs is pure reconstruction.
	s.Pipeline = &pipeline.Service{
		Live:              s.Runner.Live,
		ListRuns:          s.store.db.ListRuns,
		LatestRunArtifact: s.store.db.LatestRunArtifact,
		Template:          func() layergen.Options { return s.pipelineGenOpts },
		RepoPath: func(projectID string) (string, bool) {
			project, ok := s.project(projectID)
			if !ok {
				return "", false
			}
			return project.RepoPath, true
		},
		DefaultOutDir:   defaultPipelineDir,
		CurrentDiffHash: s.currentDiffHash,
	}
}

// WithDBPath points the server at a SQLite database file. The path is
// resolved by internal/store: empty means LETSREVIEW_DB, then the default
// ~/.letsreview/letsreview.db; ":memory:" opens the ephemeral database.
func WithDBPath(path string) Option {
	return func(s *Server) { s.dbPath = &path }
}

func NewWithStore(store *Store, static fs.FS) *Server {
	s := newServer(static)
	s.store = store
	// A fresh process serving an existing store must not inherit the
	// previous process's in-flight runs (same boot repair as New).
	recoverOrphanRuns(s.store.db)
	// And not inherit gone-branch rows either (same boot sweep as New).
	sweepGoneBranchesAtBoot(s.store.db)
	// Nor run rows the retention policy would have pruned (same as New).
	pruneRunsAtBoot(s.store.db)
	s.initRunner()
	s.routes()
	return s
}

func (s *Server) Store() *Store {
	return s.store
}

// Close releases the server's resources: the reaper goroutine stops and a
// self-opened database (New) is closed. A store handed in via NewWithStore
// stays with its owner.
//
// The handle is deliberately kept (never nil-ed): pipeline callbacks can
// still be in flight — Close does not wait for them — and a closed
// *sql.DB just rejects their writes with errors the writers already log.
// Nil-ing here would race those readers AND hand them a nil pointer to
// panic on. sql.DB.Close is idempotent, so repeated Closes are no-ops.
func (s *Server) Close() error {
	s.reaperDone.Do(func() { close(s.reaperStop) })
	if s.ownsDB && s.store != nil && s.store.db != nil {
		return s.store.db.Close()
	}
	return nil
}

func (s *Server) Serve(listener net.Listener) error {
	s.startReaper()
	srv := newHTTPServer(s.guardedHandler(listener))
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()
	<-errCh
	return nil
}

// ServeWithShutdown serves until the listener fails or ctx is canceled.
// Cancellation runs the graceful sequence: cancel every live pipeline
// (layergen kills the harness process groups via context), drain in-flight
// requests with a bounded Shutdown, then wait — bounded again — for
// pipeline goroutines so their terminal run rows reach the store before
// the caller closes it.
func (s *Server) ServeWithShutdown(ctx context.Context, listener net.Listener) error {
	s.startReaper()
	srv := newHTTPServer(s.guardedHandler(listener))
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		s.Runner.CancelAll()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		s.Runner.Wait(pipelineWaitTimeout)
		return <-errCh
	}
}

// Handler returns the fully wrapped HTTP handler: routing plus the panic
// recovery middleware (JSON 500 on /api/*, net/http default elsewhere).
func (s *Server) Handler() http.Handler {
	return withRecover(s.mux)
}

// guardedHandler pins the Host/Origin checks to the address the listener
// actually bound (the -a value may spell localhost, :0, …): requests whose
// Host names some other server — the DNS-rebinding signature — are 403'd
// before routing. Every Serve path goes through this, so the root CLI
// server and the MCP-embedded server are both guarded.
func (s *Server) guardedHandler(ln net.Listener) http.Handler {
	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		Log.Warn("serving without host pinning", "addr", ln.Addr().String())
		return s.Handler()
	}
	return withRequestGuards(host, port, s.Handler())
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /api/health", s.health)
	s.mux.HandleFunc("GET /api/status", s.status)
	s.mux.HandleFunc("GET /api/harnesses", s.handleHarnesses)
	s.mux.HandleFunc("GET /api/projects", s.listProjects)
	s.mux.HandleFunc("POST /api/projects", s.registerProject)
	s.mux.HandleFunc("DELETE /api/projects/{projectID}", s.removeProject)
	s.mux.HandleFunc("POST /api/projects/{projectID}/heartbeat", s.heartbeatProject)
	s.mux.HandleFunc("GET /api/projects/{projectID}/live", s.projectLiveDiff)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions", s.projectListSessions)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions", s.projectCreateSession)
	s.mux.HandleFunc("DELETE /api/projects/{projectID}/sessions/{id}", s.projectDeleteSession)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}", s.projectGetSession)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/events", s.projectSessionEvents)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/explain", s.projectExplain)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/feedback", s.projectAddFeedback)
	s.mux.HandleFunc("DELETE /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}", s.projectDeleteFeedback)
	s.mux.HandleFunc("PATCH /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/resolve", s.projectResolveFeedback)
	// Agent feedback loop (QALAMIO-28): gate comments to the agent, serve
	// the agent's gated queue, record/read apply notes.
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/feedback/send-to-agent", s.projectSendFeedbackToAgent)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/feedback/pending", s.projectPendingFeedback)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/feedback/applied", s.projectListAppliedFeedback)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/applied", s.projectFeedbackApplied)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/agent-payload", s.projectAgentPayload)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/submit-review", s.projectSubmitReview)
	s.mux.HandleFunc("POST /api/projects/{projectID}/sessions/{id}/explanations", s.projectAddExplanation)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/explanations", s.projectListExplanations)
	s.mux.HandleFunc("GET /api/projects/{projectID}/sessions/{id}/explanation-requests", s.projectListExplanationRequests)

	// Change-stack view model for the web UI (project-scoped).
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/overview", s.projectStackOverview)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/revision", s.projectStackRevision)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/layers/{id}", s.projectStackLayer)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/blast", s.projectStackBlast)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/files", s.projectStackFiles)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/files/{path...}", s.projectStackFile)
	s.mux.HandleFunc("POST /api/projects/{projectID}/apply-suggestion", s.projectApplySuggestion)
	s.mux.HandleFunc("GET /api/projects/{projectID}/reviews", s.projectListReviews)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/pipeline", s.projectPipeline)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/pipeline/log", s.projectPipelineLog)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/pipeline/inputs", s.projectPipelineInputs)
	s.mux.HandleFunc("POST /api/projects/{projectID}/change-stack/pipeline/retry", s.projectPipelineRetry)
	s.mux.HandleFunc("POST /api/projects/{projectID}/change-stack/pipeline/stop", s.projectPipelineStop)
	s.mux.HandleFunc("GET /api/projects/{projectID}/change-stack/pipeline/stream", s.projectPipelineStream)

	// The offline demo stack ships in the binary so the UI can preview
	// without a built bundle; the SPA is served from the embedded dist build.
	s.mux.HandleFunc("GET /demo.json", func(w http.ResponseWriter, r *http.Request) {
		demo, err := fs.ReadFile(publicFS, "web/public/demo.json")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(demo)
	})
	s.mux.Handle("/", s.spaHandler())
}

func WebStaticFS() (fs.FS, error) {
	return webStaticFS()
}

func webStaticFS() (fs.FS, error) {
	root := os.Getenv("WEB_UI_ROOT")
	if root != "" {
		return os.DirFS(root), nil
	}
	// Without WEB_UI_ROOT the embedded placeholder shell is the static root;
	// the built SPA (web/dist) takes precedence in the SPA handler.
	return fs.Sub(publicFS, "web/public")
}

func mustSub(fsys embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(fmt.Sprintf("embed subtree %q unavailable: %v", dir, err))
	}
	return sub
}

// spaHandler serves the built React SPA from the embedded dist bundle with
// index.html fallback for client-side routes. Until `npm run build` has
// produced a dist/index.html it serves the embedded placeholder shell so the
// binary always boots.
func (s *Server) spaHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Unmatched /api/ paths are API misses (unknown project, bad URL) —
		// never boot the SPA at an API path, or every hash navigation after
		// that lives under /api/… and the URL grows a stale project ID.
		if strings.HasPrefix(path.Clean("/"+r.URL.Path), "/api/") {
			writeError(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		// WEB_UI_ROOT keeps its legacy meaning: serve this static root verbatim.
		if os.Getenv("WEB_UI_ROOT") != "" {
			static, err := webStaticFS()
			if err == nil {
				http.FileServer(http.FS(static)).ServeHTTP(w, r)
				return
			}
		}
		if _, err := fs.Stat(distFS, "web/dist/index.html"); err != nil {
			placeholder, perr := fs.ReadFile(publicFS, "web/public/index.html")
			if perr != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(placeholder)
			return
		}
		dist := mustSub(distFS, "web/dist")
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		}
		if _, err := fs.Stat(dist, name); err == nil {
			if name == "index.html" {
				// The shell references content-hashed assets; always revalidate
				// it so a rebuilt binary is picked up without a hard refresh.
				w.Header().Set("Cache-Control", "no-cache")
			}
			http.FileServer(http.FS(dist)).ServeHTTP(w, r)
			return
		}
		if strings.Contains(name, ".") {
			http.NotFound(w, r)
			return
		}
		index, err := fs.ReadFile(dist, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// registerProjectRow upserts the project row (id = path + current branch,
// QALAMIO-50) and refreshes the repo's current branch row, so registration
// is idempotent per repo spelling and per branch.
func (s *Server) registerProjectRow(ctx context.Context, repoPath string, projectState string) (store.Project, error) {
	branch := gitdiff.Branch(ctx, repoPath)
	id, _, err := s.store.db.UpsertProject(repoPath, branch, projectState)
	if err != nil {
		return store.Project{}, err
	}
	if branch != "" {
		if _, err := s.store.db.UpsertBranch(id, branch); err != nil {
			Log.Error("register branch", "path", repoPath, "err", err)
		}
	}
	return s.store.db.GetProject(id)
}

func (s *Server) registerProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RepoPath string `json:"repoPath"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	project, err := NewProject(req.RepoPath)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	row, err := s.registerProjectRow(r.Context(), project.RepoPath, store.ProjectActive)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusOK, storeProject(row))
}

func (s *Server) heartbeatProject(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	row, err := s.store.db.GetProject(projectID)
	if err != nil {
		writeError(w, http.StatusNotFound, errors.New("project session not found"))
		return
	}
	if err := s.store.db.TouchProject(projectID, time.Now().UTC()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// A heartbeat from a process the reaper already marked stale means the
	// process came back (or its clock lagged): revive it.
	if row.State == store.ProjectStale {
		if err := s.store.db.SetProjectState(projectID, store.ProjectActive); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) listProjects(w http.ResponseWriter, r *http.Request) {
	// Stale rows stay in the database for history but are dead to the UI —
	// the pre-SQLite server removed them from this list entirely. The rowid
	// tiebreak keeps same-second registrations in registration order
	// (projects.id is an opaque md5 hex, not an orderable counter).
	rows, err := s.store.db.Query(`
		SELECT id, path, state, created_at, last_ping
		FROM projects
		WHERE state <> ?
		ORDER BY created_at, rowid
	`, store.ProjectStale)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer rows.Close()
	list := make([]Project, 0, 4)
	for rows.Next() {
		var row store.Project
		var created, ping int64
		if err := rows.Scan(&row.ID, &row.Path, &row.State, &created, &ping); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		row.CreatedAt = time.Unix(created, 0).UTC()
		row.LastPing = time.Unix(ping, 0).UTC()
		list = append(list, storeProject(row))
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// removeProject deregisters a project: the UI's "close". The project row
// (and via cascade its sessions, comments and runs) is deleted; the owning
// CLI process exits on its next heartbeat 404.
func (s *Server) removeProject(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if !s.store.RemoveProject(projectID) {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// pruneStale moves unpinned projects whose last heartbeat is older than
// staleAfter to projects.state 'stale'. The rows survive in the database
// (restart-visible history); the live list filters them out. It returns the
// IDs newly marked stale — the reaper's ticker calls it with time.Now,
// tests call it with fixed clocks.
func (s *Server) pruneStale(now time.Time) []string {
	cutoff := now.Add(-s.staleAfter)
	rows, err := s.store.db.ListProjects()
	if err != nil {
		return nil
	}
	var removed []string
	for _, row := range rows {
		if row.State != store.ProjectActive {
			continue
		}
		if row.LastPing.Before(cutoff) {
			if err := s.store.db.SetProjectState(row.ID, store.ProjectStale); err != nil {
				Log.Error("mark project stale", "project", row.ID, "err", err)
				continue
			}
			removed = append(removed, row.ID)
		}
	}
	sort.Strings(removed)
	return removed
}

// startReaper periodically prunes projects whose CLI process died without
// deregistering. Started with the HTTP server, exactly once per Server;
// Close stops it.
func (s *Server) startReaper() {
	s.reaperOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(s.sweepInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					s.pruneStale(time.Now().UTC())
				case <-s.reaperStop:
					return
				}
			}
		}()
	})
}

func (s *Server) projectLiveDiff(w http.ResponseWriter, r *http.Request) {
	s.liveDiffFor(w, r, r.PathValue("projectID"))
}

func (s *Server) liveDiffFor(w http.ResponseWriter, r *http.Request, projectID string) {
	project, ok := s.project(projectID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("project session not found"))
		return
	}
	req := s.diffRequest()
	req.RepoPath = project.RepoPath
	req.ContextLines = contextLinesFromQuery(r)

	files, err := gitdiff.Load(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	result := map[string]any{
		"title":   titleFor(req),
		"files":   files,
		"summary": gitdiff.Summary(files),
		"stats":   stats(files),
		"meta":    map[string]string{"repo": project.Repo, "projectID": project.ID},
	}

	writeJSON(w, http.StatusOK, result)
}

func (s *Server) projectListSessions(w http.ResponseWriter, r *http.Request) {
	s.listSessionsFor(w, r, r.PathValue("projectID"))
}

func (s *Server) listSessionsFor(w http.ResponseWriter, r *http.Request, projectID string) {
	project, ok := s.project(projectID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("project session not found"))
		return
	}

	rows, err := s.store.db.ListSessions(projectID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	sessions := make([]Session, 0, len(rows))
	for _, row := range rows {
		comments, err := s.store.db.ListComments(row.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		session := wireSession(row, project.RepoPath)
		session.Feedback = wireComments(humanComments(comments))
		sessions = append(sessions, session)
	}
	writeJSON(w, http.StatusOK, sessions)
}

func (s *Server) projectCreateSession(w http.ResponseWriter, r *http.Request) {
	s.createSessionFor(w, r, r.PathValue("projectID"))
}

func (s *Server) createSessionFor(w http.ResponseWriter, r *http.Request, projectID string) {
	project, ok := s.project(projectID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("project session not found"))
		return
	}

	var req gitdiff.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	req.RepoPath = project.RepoPath

	files, err := gitdiff.Load(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	// The raw unified diff is the session's stored identity: it survives
	// restarts and re-parses into the files the UI renders.
	raw, err := gitdiff.Raw(r.Context(), req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	branch := s.upsertBranchRow(r.Context(), projectID, project.RepoPath)
	row, err := s.store.db.CreateSession(store.Session{
		ID:        newID(),
		ProjectID: projectID,
		BranchID:  branch.ID,
		Title:     titleFor(req),
		Mode:      string(req.Mode),
		BaseRef:   req.BaseRef,
		HeadRef:   req.HeadRef,
		Diff:      raw,
		Summary:   gitdiff.Summary(files),
		Stats:     stats(files),
		Meta:      map[string]string{"repo": project.Repo, "projectID": project.ID},
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	session := wireSession(row, project.RepoPath)
	session.Files = files
	writeJSON(w, http.StatusCreated, session)
}

func (s *Server) projectGetSession(w http.ResponseWriter, r *http.Request) {
	s.getSessionFor(w, r, r.PathValue("projectID"))
}

func (s *Server) getSessionFor(w http.ResponseWriter, r *http.Request, projectID string) {
	session, ok := s.session(projectID, r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) projectDeleteSession(w http.ResponseWriter, r *http.Request) {
	s.deleteSessionFor(w, r, r.PathValue("projectID"))
}

func (s *Server) deleteSessionFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")

	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project session not found"))
		return
	}
	row, err := s.store.db.GetSession(sessionID)
	if err != nil || row.ProjectID != projectID {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}
	if err := s.store.db.DeleteSession(sessionID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) projectExplain(w http.ResponseWriter, r *http.Request) {
	s.explainFor(w, r, r.PathValue("projectID"))
}

func (s *Server) explainFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	var req struct {
		FilePath  string `json:"filePath"`
		StartLine int    `json:"startLine"`
		EndLine   int    `json:"endLine"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	stored, err := s.store.db.AddExplanationRequest(store.ExplanationRequest{
		ID:        newID(),
		SessionID: sessionID,
		FilePath:  req.FilePath,
		StartLine: req.StartLine,
		EndLine:   req.EndLine,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	explanationReq := ExplanationRequest{
		ID:        stored.ID,
		FilePath:  stored.FilePath,
		StartLine: stored.StartLine,
		EndLine:   stored.EndLine,
		CreatedAt: stored.CreatedAt,
	}
	s.store.PublishReviewEvent(ReviewEvent{
		Type:               "explanation_requested",
		ProjectID:          projectID,
		SessionID:          sessionID,
		ExplanationRequest: &explanationReq,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"summary": "Explanation requested — waiting for agent response.",
		"request": explanationReq,
	})
}

func (s *Server) projectAddFeedback(w http.ResponseWriter, r *http.Request) {
	s.addFeedbackFor(w, r, r.PathValue("projectID"))
}

func (s *Server) projectResolveFeedback(w http.ResponseWriter, r *http.Request) {
	s.resolveFeedbackFor(w, r, r.PathValue("projectID"))
}

func (s *Server) resolveFeedbackFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	feedbackID := r.PathValue("feedbackID")

	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}

	comment, err := s.store.db.GetComment(feedbackID)
	if err != nil || comment.SessionID != sessionID || comment.ProjectID != projectID {
		writeError(w, http.StatusNotFound, errors.New("feedback not found"))
		return
	}
	if err := s.store.db.ResolveComment(feedbackID, time.Now().UTC()); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "resolved"})
}

func (s *Server) addFeedbackFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	sessionRow, _, ok := s.sessionRow(projectID, sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	var req struct {
		FilePath  string `json:"filePath"`
		StartLine int    `json:"startLine"`
		EndLine   int    `json:"endLine"`
		Body      string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Body == "" {
		writeError(w, http.StatusBadRequest, errors.New("feedback body is required"))
		return
	}

	row, err := s.store.db.AddComment(store.Comment{
		ID:        newID(),
		SessionID: sessionID,
		BranchID:  sessionRow.BranchID,
		ProjectID: projectID,
		FilePath:  req.FilePath,
		StartLine: req.StartLine,
		EndLine:   req.EndLine,
		Body:      req.Body,
		Source:    store.CommentSourceHuman,
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	writeJSON(w, http.StatusCreated, Feedback{
		ID:         row.ID,
		SessionID:  row.SessionID,
		FilePath:   row.FilePath,
		StartLine:  row.StartLine,
		EndLine:    row.EndLine,
		Body:       row.Body,
		CreatedAt:  row.CreatedAt,
		Resolved:   row.Resolved,
		ResolvedAt: row.ResolvedAt,
	})
}

func (s *Server) projectDeleteFeedback(w http.ResponseWriter, r *http.Request) {
	s.deleteFeedbackFor(w, r, r.PathValue("projectID"))
}

func (s *Server) deleteFeedbackFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	feedbackID := r.PathValue("feedbackID")
	comment, err := s.store.db.GetComment(feedbackID)
	if err != nil || comment.SessionID != sessionID || comment.ProjectID != projectID {
		writeError(w, http.StatusNotFound, errors.New("feedback not found"))
		return
	}
	if err := s.store.db.DeleteComment(feedbackID); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) projectAgentPayload(w http.ResponseWriter, r *http.Request) {
	s.agentPayloadFor(w, r, r.PathValue("projectID"))
}

func (s *Server) projectSubmitReview(w http.ResponseWriter, r *http.Request) {
	s.submitReviewFor(w, r, r.PathValue("projectID"))
}

func (s *Server) agentPayloadFor(w http.ResponseWriter, r *http.Request, projectID string) {
	_, comments, ok := s.sessionRow(projectID, r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	payload := make([]AgentComment, 0, len(comments))
	for _, feedback := range wireComments(comments) {
		payload = append(payload, AgentComment{
			ID:         feedback.ID,
			FilePath:   feedback.FilePath,
			StartLine:  feedback.StartLine,
			EndLine:    feedback.EndLine,
			Body:       feedback.Body,
			CreatedAt:  feedback.CreatedAt,
			Resolved:   feedback.Resolved,
			ResolvedAt: feedback.ResolvedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string][]AgentComment{"comments": payload})
}

func (s *Server) submitReviewFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionRow, comments, ok := s.sessionRow(projectID, r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	project, ok := s.project(projectID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}

	// Only unresolved comments travel to the agent, exactly as before.
	submitted := make([]AgentComment, 0, len(comments))
	agentRows := make([]store.Comment, 0, len(comments))
	for _, feedback := range wireComments(comments) {
		if feedback.Resolved {
			continue
		}
		comment := AgentComment{
			ID:         feedback.ID,
			FilePath:   feedback.FilePath,
			StartLine:  feedback.StartLine,
			EndLine:    feedback.EndLine,
			Body:       feedback.Body,
			CreatedAt:  feedback.CreatedAt,
			Resolved:   feedback.Resolved,
			ResolvedAt: feedback.ResolvedAt,
		}
		submitted = append(submitted, comment)
		agentRows = append(agentRows, store.Comment{
			// The submitted snapshot rows are the review history; their ids
			// are fresh so they never collide with the human rows they
			// mirror (the wire payload keeps the original ids the agent
			// resolves against).
			ID:        newID(),
			SessionID: sessionRow.ID,
			BranchID:  sessionRow.BranchID,
			ProjectID: projectID,
			FilePath:  comment.FilePath,
			StartLine: comment.StartLine,
			EndLine:   comment.EndLine,
			Body:      comment.Body,
			Source:    store.CommentSourceAgent,
			CreatedAt: comment.CreatedAt,
		})
	}

	filePaths := make([]string, 0, len(sessionFiles(sessionRow)))
	for _, f := range sessionFiles(sessionRow) {
		filePaths = append(filePaths, f.Path)
	}

	review := SubmittedReview{
		SessionID:   sessionRow.ID,
		Comments:    submitted,
		SubmittedAt: time.Now().UTC(),
		RepoPath:    project.RepoPath,
		Files:       filePaths,
		Summary:     sessionRow.Summary,
	}

	// One transaction: the agent comment rows plus the announcing event, or
	// nothing. This replaces the reviews.json append.
	diffHash, _ := s.currentDiffHash(r.Context(), projectID)
	branch := gitdiff.Branch(r.Context(), project.RepoPath)
	payload, err := json.Marshal(reviewEventPayload{
		Review:   &review,
		DiffHash: diffHash,
		BaseRef:  s.baseRef,
		Branch:   branch,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	seq, err := s.store.db.SubmitReview(store.ReviewSubmission{
		SessionID: sessionRow.ID,
		ProjectID: projectID,
		EventType: "review_submitted",
		Payload:   payload,
		Comments:  agentRows,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.store.notify(ReviewEvent{
		Seq:       seq,
		Type:      "review_submitted",
		ProjectID: projectID,
		SessionID: sessionRow.ID,
		CreatedAt: review.SubmittedAt,
		Review:    &review,
	})

	// Auxiliary sinks (e.g. GitHub PR comments) get the review too; the
	// store already holds it, so sink failures must not fail the submit.
	for _, sink := range s.reviewSinks {
		if err := sink.PublishReview(r.Context(), projectID, review); err != nil {
			Log.Error("review sink", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "submitted", "sessionId": sessionRow.ID, "commentCount": len(submitted)})
}

// sessionFiles re-parses the stored diff into the session's files.
func sessionFiles(row store.Session) []gitdiff.File {
	return gitdiff.ParseUnified(row.Diff)
}

// projectListReviews returns the project's persisted review history, newest
// first, rebuilt from the project's review_submitted events.
func (s *Server) projectListReviews(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}
	events, err := s.store.db.ListEvents(projectID, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	list := []ReviewRecord{}
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		if event.Type != "review_submitted" {
			continue
		}
		var payload reviewEventPayload
		if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.Review == nil {
			continue
		}
		review := payload.Review
		list = append(list, ReviewRecord{
			ID:           fmt.Sprintf("%s-%d", review.SessionID, review.SubmittedAt.Unix()),
			SessionID:    review.SessionID,
			SubmittedAt:  review.SubmittedAt,
			DiffHash:     payload.DiffHash,
			BaseRef:      payload.BaseRef,
			Branch:       payload.Branch,
			CommentCount: len(review.Comments),
			Comments:     review.Comments,
		})
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) projectAddExplanation(w http.ResponseWriter, r *http.Request) {
	s.addExplanationFor(w, r, r.PathValue("projectID"))
}

func (s *Server) addExplanationFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	var req struct {
		FilePath  string `json:"filePath"`
		StartLine int    `json:"startLine"`
		EndLine   int    `json:"endLine"`
		Body      string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Body == "" {
		writeError(w, http.StatusBadRequest, errors.New("explanation body is required"))
		return
	}

	explanation := Explanation{
		ID:        newID(),
		FilePath:  req.FilePath,
		StartLine: req.StartLine,
		EndLine:   req.EndLine,
		Body:      req.Body,
		CreatedAt: time.Now().UTC(),
	}

	if _, err := s.store.db.AddExplanation(store.Explanation{
		ID:        explanation.ID,
		SessionID: sessionID,
		FilePath:  explanation.FilePath,
		StartLine: explanation.StartLine,
		EndLine:   explanation.EndLine,
		Body:      explanation.Body,
		CreatedAt: explanation.CreatedAt,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	// An agent explanation answers the matching open request.
	for _, reqRow := range mustListRequests(s.store.db, sessionID) {
		if reqRow.FilePath == req.FilePath && reqRow.StartLine == req.StartLine && reqRow.EndLine == req.EndLine && !reqRow.Resolved {
			if err := s.store.db.ResolveExplanationRequest(reqRow.ID); err != nil {
				Log.Error("resolve explanation request", "id", reqRow.ID, "err", err)
			}
		}
	}

	// Record the event so long-poll clients (and the replayed log after a
	// restart) see the explanation, the same as every other producer.
	s.store.PublishReviewEvent(ReviewEvent{
		Type:        "explanation_submitted",
		ProjectID:   projectID,
		SessionID:   sessionID,
		Explanation: &explanation,
	})

	writeJSON(w, http.StatusCreated, explanation)
}

// projectSessionEvents adapts the route to the project-scoped serve helper.
func (s *Server) projectSessionEvents(w http.ResponseWriter, r *http.Request) {
	s.sessionEventsFor(w, r, r.PathValue("projectID"))
}

// sessionEventsFor serves the session's review events after a sequence
// number: the long-poll replay source for MCP clients, backed by the
// events table (empty list, not an error, when there is nothing new).
func (s *Server) sessionEventsFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}
	events := s.store.GetEventsAfter(sessionID, eventsAfterFromQuery(r))
	if events == nil {
		events = []ReviewEvent{}
	}
	writeJSON(w, http.StatusOK, events)
}

// eventsAfterFromQuery parses the ?after= sequence cursor; missing or
// invalid means "from the beginning" (0), like contextLinesFromQuery.
func eventsAfterFromQuery(r *http.Request) int64 {
	value := r.URL.Query().Get("after")
	if value == "" {
		return 0
	}
	after, err := strconv.ParseInt(value, 10, 64)
	if err != nil || after < 0 {
		return 0
	}
	return after
}

// mustListRequests lists a session's explanation requests, logging instead
// of failing: the list is derived state.
func mustListRequests(db *store.DB, sessionID string) []store.ExplanationRequest {
	rows, err := db.ListExplanationRequests(sessionID)
	if err != nil {
		Log.Error("list explanation requests", "err", err)
		return nil
	}
	return rows
}

func (s *Server) projectListExplanations(w http.ResponseWriter, r *http.Request) {
	s.listExplanationsFor(w, r, r.PathValue("projectID"))
}

func (s *Server) listExplanationsFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	explanations := s.store.GetExplanations(projectID, sessionID)
	if explanations == nil {
		explanations = []Explanation{}
	}
	writeJSON(w, http.StatusOK, explanations)
}

func (s *Server) projectListExplanationRequests(w http.ResponseWriter, r *http.Request) {
	s.listExplanationRequestsFor(w, r, r.PathValue("projectID"))
}

func (s *Server) listExplanationRequestsFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	requests := s.store.GetExplanationRequests(sessionID)
	if requests == nil {
		requests = []ExplanationRequest{}
	}
	writeJSON(w, http.StatusOK, requests)
}

func (s *Server) CreateSessionForProject(ctx context.Context, projectID string, req gitdiff.Request) (*Session, error) {
	project, ok := s.project(projectID)
	if !ok {
		return nil, errors.New("project not found")
	}
	req.RepoPath = project.RepoPath

	files, err := gitdiff.Load(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("load diff: %w", err)
	}
	raw, err := gitdiff.Raw(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("render diff: %w", err)
	}

	branch := s.upsertBranchRow(ctx, projectID, project.RepoPath)
	row, err := s.store.db.CreateSession(store.Session{
		ID:        newID(),
		ProjectID: projectID,
		BranchID:  branch.ID,
		Title:     titleFor(req),
		Mode:      string(req.Mode),
		BaseRef:   req.BaseRef,
		HeadRef:   req.HeadRef,
		Diff:      raw,
		Summary:   gitdiff.Summary(files),
		Stats:     stats(files),
		Meta:      map[string]string{"repo": project.Repo, "projectID": project.ID},
		CreatedAt: time.Now().UTC(),
	})
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	session := wireSession(row, project.RepoPath)
	session.Files = files
	return &session, nil
}

func (s *Server) project(id string) (Project, bool) {
	row, err := s.store.db.GetProject(id)
	if err != nil {
		return Project{}, false
	}
	return storeProject(row), true
}

// humanComments keeps only reviewer-written rows: agent-source snapshots
// (submitted reviews, imported history) are review history, never live
// feedback a human resolves.
func humanComments(comments []store.Comment) []store.Comment {
	human := make([]store.Comment, 0, len(comments))
	for _, c := range comments {
		if c.Source == store.CommentSourceHuman {
			human = append(human, c)
		}
	}
	return human
}

// sessionRow loads the stored session plus its human comments, verifying
// the session belongs to projectID. Agent-source rows (submitted snapshots,
// imported history) are review history, not live feedback.
func (s *Server) sessionRow(projectID, id string) (store.Session, []store.Comment, bool) {
	row, err := s.store.db.GetSession(id)
	if err != nil || row.ProjectID != projectID {
		return store.Session{}, nil, false
	}
	comments, err := s.store.db.ListComments(id)
	if err != nil {
		return store.Session{}, nil, false
	}
	return row, humanComments(comments), true
}

func (s *Server) session(projectID string, id string) (Session, bool) {
	row, comments, ok := s.sessionRow(projectID, id)
	if !ok {
		return Session{}, false
	}
	project, ok := s.project(projectID)
	if !ok {
		return Session{}, false
	}
	session := wireSession(row, project.RepoPath)
	session.Feedback = wireComments(comments)
	s.stampSentAt(session.Feedback)
	return session, true
}

// upsertBranchRow registers the repo's current branch row, best-effort: a
// git or store failure returns the zero Branch (callers that strictly need
// the row — session/run inserts — surface the FK error then).
func (s *Server) upsertBranchRow(ctx context.Context, projectID, repoPath string) store.Branch {
	name := gitdiff.Branch(ctx, repoPath)
	if name == "" {
		name = "HEAD"
	}
	branch, err := s.store.db.UpsertBranch(projectID, name)
	if err != nil {
		Log.Error("upsert branch", "branch", name, "path", repoPath, "err", err)
		return store.Branch{}
	}
	return branch
}

// refreshBranchOnDiffChange re-registers the repo's branch row when the
// reviewed diff changed, so a branch switch is picked up by the UI's polling
// without a restart.
func (s *Server) refreshBranchOnDiffChange(ctx context.Context, projectID, repoPath, diffHash string) {
	if diffHash == "" {
		return
	}
	s.branchMu.Lock()
	changed := s.branchSeen[projectID] != diffHash
	s.branchSeen[projectID] = diffHash
	s.branchMu.Unlock()
	if changed {
		s.upsertBranchRow(ctx, projectID, repoPath)
	}
}

func stats(files []gitdiff.File) map[string]int {
	result := map[string]int{"files": len(files), "additions": 0, "deletions": 0}
	for _, file := range files {
		result["additions"] += file.Additions
		result["deletions"] += file.Deletions
	}
	return result
}

func titleFor(req gitdiff.Request) string {
	switch req.Mode {
	case gitdiff.ModeStaged:
		return "Staged changes"
	case gitdiff.ModeRefs:
		return "Branch diff " + req.BaseRef
	default:
		return "Working tree vs HEAD"
	}
}

func NewProject(repoPath string) (Project, error) {
	absRepo, err := filepath.Abs(repoPath)
	if err != nil {
		return Project{}, err
	}
	if _, err := os.Stat(absRepo); err != nil {
		return Project{}, err
	}
	now := time.Now().UTC()
	id, err := store.ProjectID(absRepo, gitdiff.Branch(context.Background(), absRepo))
	if err != nil {
		return Project{}, err
	}
	return Project{
		ID:        id,
		RepoPath:  absRepo,
		Repo:      filepath.Base(absRepo),
		CreatedAt: now,
		LastPing:  now,
	}, nil
}

func contextLinesFromQuery(r *http.Request) int {
	value := r.URL.Query().Get("contextLines")
	if value == "" {
		return 0
	}
	lines, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return lines
}

// defaultPipelineDir is the LEGACY shared artifact directory root
// (pre-QALAMIO-50 layout, keyed by the old md5(path) id). Runs land in
// runs/<snapshotID>/ under it (QALAMIO-54) and content serves from the
// DB; the legacy root only keeps pre-DB imports and retry state findable.
func defaultPipelineDir(absRepo string) string {
	legacy, err := store.LegacyProjectID(absRepo)
	if err != nil {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "share", "letsreview", "layers", legacy)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func newID() string {
	var bytes [8]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	}
	return hex.EncodeToString(bytes[:])
}
