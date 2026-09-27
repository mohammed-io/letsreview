// Package runner owns the review-pipeline run lifecycle on the server's
// behalf: at most one live *layergen.Pipeline per project, admitted under a
// single lock; the background goroutines that run and retry them; the
// pipeline_runs rows that record them; and the graceful-shutdown contract
// (cancel every live context, then wait for the goroutines' terminal row
// writes before the store closes).
//
// The package is an engine, not an HTTP surface: everything user-visible
// (SSE fan-out, stack-cache invalidation, retention policy, snapshot
// reconstruction) stays with the caller and is wired in as dependencies —
// callbacks for the events the run lifecycle produces, functions for the
// lookups it needs. Store access goes through the narrow consumer-side
// Store interface below; every store touch tolerates a closed database
// (logged error) instead of panicking on it, because layergen's pass
// goroutines can outlive the caller's shutdown.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/mohammed-io/letsreview/internal/gitdiff"
	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// Sentinel errors surfaced to callers so handlers can map them to the same
// responses the pre-extraction adapter produced.
var (
	// ErrDraining refuses new work once shutdown started. Its message is
	// the one runs are failed with when shutdown catches them mid-setup.
	ErrDraining = errors.New("server is shutting down")
	// ErrAlreadyStarting rejects a second concurrent start for one
	// project: the first run holds the project's live-run slot. Callers
	// surface it as a conflict, not a failure — the run it raced is the
	// one to watch.
	ErrAlreadyStarting = errors.New("pipeline run already starting")
	// ErrProjectNotFound is returned when the project lookup fails.
	ErrProjectNotFound = errors.New("project not found")
	// ErrNoLiveRun is returned by the retry entry points when the project
	// has no live pipeline (callers then offer the generate path).
	ErrNoLiveRun = errors.New("no live pipeline run")
)

// cancelEntry is one live run/retry context. Every live context gets its
// own entry in the project's set: a lone-pass retry runs next to its run's
// remaining passes, so a single per-project slot would orphan its previous
// owner and leave it running past shutdown.
type cancelEntry struct {
	fn context.CancelFunc
}

// Deps wires the manager to its host. Store, Prune and Project are
// required for a useful manager; every callback is nil-safe (nil simply
// skips the fan-out).
type Deps struct {
	// Store is the persistence seam for run rows, pass mirrors, logs,
	// inputs, artifacts and branch rows.
	Store Store
	// Log receives the manager's diagnostics; nil defaults to
	// slog.Default.
	Log *slog.Logger
	// Prune applies the host's run-retention policy to a project. Fired
	// on every terminal and skipped write.
	Prune func(projectID string)
	// Project resolves a project id to its repo path — the admission
	// path looks the project up while holding the project's live-run
	// slot, so an unknown project releases the slot like any other
	// failed setup.
	Project func(projectID string) (repoPath string, ok bool)
	// BaseRef is the default diff base for starts without an explicit
	// one.
	BaseRef string
	// DefaultOutDir resolves the legacy artifact directory for a repo
	// path when a start names none.
	DefaultOutDir func(repoPath string) string
	// OnPassCurrent fires on every pass transition of the CURRENT pipe
	// before the row mirror, and once more when a run finishes: the host
	// evicts its per-project content cache here so the UI picks up a
	// freshly written artifact without waiting for the full pipeline.
	// Runs from a retired pipeline never fire it.
	OnPassCurrent func(projectID string)
	// OnPass fans out one pass completion of the current pipe (SSE).
	OnPass func(projectID string, ps layergen.PassState)
	// OnLogAppended fans out a pass's FULL captured log after a chunk
	// landed in the store (SSE, full frames so mid-pass joiners stay
	// consistent).
	OnLogAppended func(projectID string, pass layergen.PassName, fullLog string)
	// OnRunDone fires after a fresh run finished and its run row landed,
	// for the current pipe only.
	OnRunDone func(projectID string, err error)
	// OnRetryDone fires after a retry goroutine finished, for the
	// current pipe only.
	OnRetryDone func(projectID string)
	// OnSkipped reports an empty-diff skip (a terminal ready row without
	// an AI pass) to any stream already connected for the project.
	OnSkipped func(projectID string)
}

// Manager owns the projects' pipeline run lifecycle. Create one per server
// with NewManager.
type Manager struct {
	deps Deps
	log  *slog.Logger

	// mu guards the live-run maps and draining, exactly as the
	// pre-extraction adapter's pipelineMu did.
	mu       sync.Mutex
	pipes    map[string]*layergen.Pipeline
	rowIDs   map[string]int64
	cancels  map[string]map[*cancelEntry]struct{}
	draining bool
	// wg tracks the goroutines that still write pipeline state, so the
	// host's shutdown can wait for their terminal row writes (bounded by
	// Wait).
	wg sync.WaitGroup
	// passMu serializes recordPasses. Describe, security and review
	// complete concurrently; without the lock their read-snapshot-then-
	// write cycles interleave and lose updates — the run row would keep
	// a finished pass "running" forever, which the restart snapshot and
	// the SSE replay both read. (Per-manager instead of the old package
	// global: runs of different managers share no row.)
	passMu sync.Mutex
	// artifactMu orders file reads with DB writes across concurrent run
	// and retry callbacks, preventing stale partial content from winning.
	artifactMu sync.Mutex
}

// NewManager builds a manager around the given dependencies.
func NewManager(deps Deps) *Manager {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	return &Manager{
		deps:    deps,
		log:     deps.Log,
		pipes:   map[string]*layergen.Pipeline{},
		rowIDs:  map[string]int64{},
		cancels: map[string]map[*cancelEntry]struct{}{},
	}
}

// StartSpec names the project and carries the harness configuration for
// the run. RepoPath/BaseRef/OutDir may stay empty: the manager fills them
// from its project lookup, base ref and default-dir resolver, under the
// project's reserved live-run slot.
type StartSpec struct {
	ProjectID string
	Harness   layergen.Options
}

// StartResult reports what Start did. Skipped marks the empty-diff case:
// nothing launched, a ready row was recorded, and Start returns
// layergen.ErrEmptyDiff alongside.
type StartResult struct {
	Pipe    *layergen.Pipeline
	Skipped bool
}

// Start creates the project's pipeline and runs it in the background.
// A second call while a run is in flight is a no-op returning the live
// pipe. An empty review scope (no differences, whitespace-trimmed) starts
// nothing and returns ErrEmptyDiff: callers skip the pipeline instead of
// failing it.
//
// The caller's ctx is only used for the synchronous setup (scope check,
// diff hash, branch row). The run itself lives on a manager-owned context
// — an HTTP request context dies the moment the handler returns, which
// would kill a retry-started pipeline in its first pass. The host cancels
// runs itself via CancelAll during graceful shutdown, which is also what
// makes layergen kill the harness process groups.
//
// Every start (and the empty-scope skip) also records a pipeline_runs row
// — the manager is the only writer; internal/layergen never touches the
// store. The row carries the current harness process pid and the diff hash
// the run reviews.
func (m *Manager) Start(ctx context.Context, spec StartSpec) (StartResult, error) {
	projectID := spec.ProjectID
	m.mu.Lock()
	if m.draining {
		m.mu.Unlock()
		return StartResult{}, ErrDraining
	}
	if pipe, ok := m.pipes[projectID]; ok && pipe.Running() {
		m.mu.Unlock()
		return StartResult{Pipe: pipe}, nil
	}
	if len(m.cancels[projectID]) > 0 {
		// A run is being set up, or a retry is live, for this project.
		// Admitting a second start here would race two state machines
		// over the same artifacts and double-register pipeline_runs
		// rows.
		m.mu.Unlock()
		return StartResult{}, ErrAlreadyStarting
	}
	// Reserve the project's live-run slot under the same lock that ran
	// the checks above: two concurrent first-starts can no longer both
	// pass admission and race the swap below. The reserved context is
	// the one the run will use, so a shutdown landing mid-setup still
	// cancels it.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	entry := &cancelEntry{fn: cancel}
	m.addCancelLocked(projectID, entry)
	m.mu.Unlock()
	fail := func(err error) (StartResult, error) {
		m.releaseCancel(projectID, entry)
		return StartResult{}, err
	}
	repoPath, ok := m.deps.Project(projectID)
	if !ok {
		return fail(ErrProjectNotFound)
	}
	opts := spec.Harness
	if opts.RepoPath == "" {
		opts.RepoPath = repoPath
	}
	if opts.BaseRef == "" {
		opts.BaseRef = m.deps.BaseRef
	}
	if opts.OutDir == "" {
		opts.OutDir = m.deps.DefaultOutDir(repoPath)
	}
	empty, err := opts.EmptyScope(ctx)
	if err != nil {
		return fail(err)
	}
	branch := m.upsertBranchRow(ctx, projectID, repoPath)
	if empty {
		m.recordSkippedRun(projectID, branch, opts)
		m.releaseCancel(projectID, entry)
		return StartResult{Skipped: true}, layergen.ErrEmptyDiff
	}

	now := time.Now().UTC()
	diffHash := diffHashFor(ctx, opts)
	rowID, err := m.deps.Store.CreatePipelineRun(store.PipelineRun{
		RunID:      newID(),
		ProjectID:  projectID,
		BranchID:   branch.ID,
		State:      store.RunRunning,
		PID:        os.Getpid(),
		DiffHash:   diffHash,
		BaseRef:    opts.BaseRef,
		HeadCommit: gitdiff.HeadCommit(ctx, repoPath),
		CreatedAt:  now,
		StartedAt:  &now,
	})
	if err != nil {
		// Persistence never breaks a running review pipeline; the run
		// still has its state.json snapshot on disk.
		m.log.Error("record pipeline run", "project", projectID, "err", err)
		rowID = 0
	}

	prevOnPass := opts.OnPass
	var pipe *layergen.Pipeline
	opts.OnPass = func(ps layergen.PassState) {
		m.HandlePass(projectID, rowID, pipe, opts.OutDir, ps, prevOnPass)
	}
	if rowID != 0 {
		// CI-style pass logs: every harness invocation's stdout appends
		// to the run row, and the full log fans out to subscribers.
		// Persistence failures never break the running pass. Retries
		// reuse this pipeline's callbacks, so retried attempts land
		// under the same run row.
		opts.OnPassLog = func(pass layergen.PassName, chunk string) {
			m.onPassLog(projectID, rowID, pass, chunk)
		}
		// Per-invocation input inspector: every invocation's prompt,
		// command line, and staged payloads persist at invocation
		// start, queryable while the pass still runs. No event — the
		// capture is immutable once written, so the host fetches on
		// demand (and re-polls while the pass runs).
		opts.OnPassInputs = func(pass layergen.PassName, inv layergen.PassInvocation) {
			m.onPassInputs(rowID, pass, inv)
		}
	}
	pipe = layergen.NewPipeline(opts)
	m.mu.Lock()
	m.pipes[projectID] = pipe
	m.rowIDs[projectID] = rowID
	m.mu.Unlock()
	if !m.trackGoroutine() {
		// The host started draining between the checks above; never let
		// a run outlive shutdown. Finish the row so it cannot linger as
		// a phantom running run.
		m.releaseCancel(projectID, entry)
		m.finishPipelineRun(projectID, rowID, errors.New("server is shutting down"))
		return StartResult{Pipe: pipe}, ErrDraining
	}
	go func() {
		defer m.wg.Done()
		outcome, err := pipe.Run(runCtx)
		m.pipelineFinished(projectID, rowID, pipe, outcome.Result, err)
		m.finishPipelineRun(projectID, rowID, err)
		if m.current(projectID, pipe) {
			m.fireOnRunDone(projectID, err)
		}
		m.releaseCancel(projectID, entry)
	}()
	return StartResult{Pipe: pipe}, nil
}

// Live returns the project's current pipeline, or nil. A returned pipe may
// already be retired (replaced by a newer run) by the time the caller uses
// it; identity checks remain the manager's job.
func (m *Manager) Live(projectID string) *layergen.Pipeline {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pipes[projectID]
}

// Running reports whether the project's live pipeline has a pass in
// flight.
func (m *Manager) Running(projectID string) bool {
	m.mu.Lock()
	pipe, ok := m.pipes[projectID]
	m.mu.Unlock()
	return ok && pipe.Running()
}

// current reports whether pipe is still the project's registered
// pipeline: a retired run's late callbacks must not refresh UI state over
// what a newer run published.
func (m *Manager) current(projectID string, pipe *layergen.Pipeline) bool {
	m.mu.Lock()
	cur := m.pipes[projectID]
	m.mu.Unlock()
	return cur == pipe
}

// addCancelLocked registers one live run/retry context. The caller holds
// mu.
func (m *Manager) addCancelLocked(projectID string, entry *cancelEntry) {
	set := m.cancels[projectID]
	if set == nil {
		set = make(map[*cancelEntry]struct{})
		m.cancels[projectID] = set
	}
	set[entry] = struct{}{}
}

// releaseCancel removes one run/retry's entry from the project's cancel
// set and cancels its context (a spent cancel call is a no-op, but it
// also releases the context's resources on the failure paths).
func (m *Manager) releaseCancel(projectID string, entry *cancelEntry) {
	m.mu.Lock()
	if set := m.cancels[projectID]; set != nil {
		delete(set, entry)
		if len(set) == 0 {
			delete(m.cancels, projectID)
		}
	}
	m.mu.Unlock()
	entry.fn()
}

// trackGoroutine registers one background goroutine that writes pipeline
// state, refusing while the manager is draining. The bool reports whether
// the goroutine was admitted (callers skip spawning otherwise).
func (m *Manager) trackGoroutine() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.draining {
		return false
	}
	m.wg.Add(1)
	return true
}

// CancelProject cancels every tracked run/retry context of one project —
// the graceful-stop path: layergen SIGTERMs each harness process group
// (SIGKILL after a 3s grace). Entries remove themselves as their
// goroutines finish. Reports how many live contexts were cancelled; zero
// means nothing was running.
func (m *Manager) CancelProject(projectID string) int {
	m.mu.Lock()
	set := m.cancels[projectID]
	n := len(set)
	for entry := range set {
		entry.fn()
	}
	m.mu.Unlock()
	return n
}

// CancelProjects reports the number of projects that still hold live
// cancel entries.
func (m *Manager) CancelProjects() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.cancels)
}

// CancelAll cancels every live pipeline context. layergen kills each
// harness's whole process group when its context fires, so this — not
// process chasing — is what keeps agent subprocesses from outliving the
// host. Also flips the manager to draining: no new pipelines or retries
// may start while shutdown is in flight.
func (m *Manager) CancelAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.draining = true
	for id, set := range m.cancels {
		for entry := range set {
			entry.fn()
		}
		delete(m.cancels, id)
	}
}

// Wait blocks until every tracked background pipeline goroutine has
// returned (so terminal pipeline_runs writes land before the store closes)
// or the timeout fires. CancelAll sets draining first, so no goroutine can
// join the group after Wait starts.
func (m *Manager) Wait(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		m.log.Warn("shutdown proceeding with pipeline goroutines still finishing")
	}
}

// CancelAllAndWait cancels every live context and waits (bounded) for the
// tracked goroutines — the shutdown sequence for hosts that drain HTTP
// elsewhere or not at all.
func (m *Manager) CancelAllAndWait(timeout time.Duration) {
	m.CancelAll()
	m.Wait(timeout)
}

// LockState and UnlockState expose the manager's live-state mutex so tests
// can serialize against live-pipe reads (e.g. the SSE reserve-vs-read
// window). Production code uses the typed accessors.
func (m *Manager) LockState()   { m.mu.Lock() }
func (m *Manager) UnlockState() { m.mu.Unlock() }

// fireOnRunDone fans the terminal run event out to the host (nil-safe).
func (m *Manager) fireOnRunDone(projectID string, err error) {
	if m.deps.OnRunDone != nil {
		m.deps.OnRunDone(projectID, err)
	}
}
