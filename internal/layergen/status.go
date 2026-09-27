package layergen

import (
	"fmt"
	"sync"
	"time"

	"github.com/mohammed-io/letsreview/internal/changestack"
)

// PassName identifies one review pipeline pass.
type PassName string

// Pipeline passes. Layering runs first and alone; describe, security,
// review, and diagrams run concurrently afterward. Describe writes hunk
// and file summaries plus the overview; diagrams independently maps flows.
// A layer failure prevents downstream analysis from starting.
const (
	PassLayers   PassName = "layers"
	PassDescribe PassName = "describe"
	PassSecurity PassName = "security"
	PassReview   PassName = "review"
	PassDiagrams PassName = "diagrams"
	// Second-opinion corroboration runners (not part of the visible
	// pass state machine; they never veto or inflate primary findings).
	PassSecuritySecond PassName = "security-second"
	PassReviewSecond   PassName = "review-second"
)

// PassStatus is the lifecycle of a single pass.
type PassStatus string

const (
	// PassPending means the pass has not started yet (waiting on an
	// upstream pass, or never attempted).
	PassPending PassStatus = "pending"
	// PassRunning means the agent harness is executing the pass now.
	PassRunning PassStatus = "running"
	// PassDone means the pass wrote a validated artifact.
	PassDone PassStatus = "done"
	// PassFailed means the pass errored or produced invalid JSON. It can
	// be retried without re-running upstream passes that already succeeded.
	PassFailed PassStatus = "failed"
	// PassIdle is the overall state when no pass has ever been attempted.
	PassIdle PassStatus = "idle"
)

// Pass titles for human-readable progress and the UI.
var passTitles = map[PassName]string{
	PassLayers:   "Layering",
	PassDescribe: "Summaries",
	PassSecurity: "Security analysis",
	PassReview:   "Code review",
	PassDiagrams: "Diagrams",
}

// Title returns the pass's human-readable display name. The registry is
// the single source of truth — display names are data on the pass, never
// duplicated at call sites. Unknown names (second-opinion runners) fall
// back to their raw name.
func (n PassName) Title() string {
	if t, ok := passTitles[n]; ok {
		return t
	}
	return string(n)
}

// PassState is the observable state of one pipeline pass: its lifecycle,
// which harness/model ran it, how long it took, and the failure (if any).
type PassState struct {
	Name       PassName   `json:"name"`
	Title      string     `json:"title"`
	Status     PassStatus `json:"status"`
	Harness    string     `json:"harness"`
	Model      string     `json:"model"`
	Attempt    int        `json:"attempt"`
	StartedAt  time.Time  `json:"startedAt,omitempty"`
	FinishedAt time.Time  `json:"finishedAt,omitempty"`
	DurationMs int64      `json:"durationMs"`
	Error      string     `json:"error,omitempty"`
}

// Duration reports how long the pass ran (or has been running).
func (p PassState) Duration() time.Duration {
	if p.DurationMs > 0 {
		return time.Duration(p.DurationMs) * time.Millisecond
	}
	if !p.StartedAt.IsZero() {
		return time.Since(p.StartedAt)
	}
	return 0
}

// PipelineStatus is the JSON snapshot served to the UI: per-pass states plus
// the derived overall state. DiffHash identifies the diff the run was
// generated from (provenance); RunID identifies the immutable snapshot a
// retry reuses. Stale is filled in by the server when the live diff no
// longer matches that hash.
type PipelineStatus struct {
	Overall   PassStatus  `json:"overall"`
	Passes    []PassState `json:"passes"`
	UpdatedAt time.Time   `json:"updatedAt"`
	DiffHash  string      `json:"diffHash,omitempty"`
	RunID     string      `json:"runId,omitempty"`
	Stale     *bool       `json:"stale,omitempty"`
}

// Pipeline runs the five review passes, recording a PassState per
// pass. It is the state machine behind `letsreview layers` and the server's
// background generation: the UI polls Snapshot while passes run, and Retry
// re-runs from a failed (or chosen) pass without redoing upstream work.
type Pipeline struct {
	mu sync.Mutex
	// mergeMu orders snapshot reads and publication so an older partial
	// merge cannot overwrite a newer complete artifact during a retry.
	mergeMu sync.Mutex
	opts    Options
	passes  []PassState
	// result accumulates artifact paths as passes complete so a retry keeps
	// upstream outputs.
	result Result
	done   bool
	runErr error
	// diffHash fingerprints the diff this run is generating from, and
	// statePath is where the state machine persists (<repo>/.git/letsreview/
	// state.json). statePath is empty when there is no repo path (tests).
	diffHash  string
	statePath string
	// reviewCtx is the Go-built trusted manifest for the current staged
	// diff; manifest is its grouping-enforcement projection; reg indexes
	// the evidence IDs candidates may cite. layerByFile is the validated
	// grouping; securityCands/reviewCands hold validated (reconciled)
	// candidates so findings can be re-published with final layer IDs.
	// Anything that does not exist in these is rejected, never repaired.
	reviewCtx     *ReviewContext
	manifest      DiffManifest
	reg           *evidenceRegistry
	layerByFile   map[string]int
	securityCands []Candidate
	reviewCands   []Candidate
	// layerDiagrams holds the sequence diagrams from the diagrams pass,
	// merged into findings-output.json at doMerge time.
	layerDiagrams []changestack.LayerDiagramsIn
	// snapshot is the immutable identity of the run that owns the current
	// artifacts; retries reuse its persisted bytes instead of re-rendering
	// a possibly-changed working tree.
	snapshot RunSnapshot
	// inputsMu guards the per-invocation input registry (QALAMIO-65):
	// stagedInputs holds the payload files promptPayload staged per pass
	// since that pass's last invocation, and invocationSeq counts a pass's
	// invocations (1-based). The parallel tier runs four passes on one
	// Pipeline, so every touch is mutex-guarded and scoped by pass.
	inputsMu      sync.Mutex
	stagedInputs  map[PassName][]PassInputFile
	invocationSeq map[PassName]int
}

// NewPipeline builds the state machine for one run. All passes start pending.
func NewPipeline(opts Options) *Pipeline {
	runners := opts.runners("", "")
	passes := make([]PassState, 0, 5)
	for _, name := range []PassName{PassLayers, PassDescribe, PassSecurity, PassReview, PassDiagrams} {
		r := runners[name]
		passes = append(passes, PassState{
			Name:    name,
			Title:   name.Title(),
			Status:  PassPending,
			Harness: harnessDisplayName(r.Bin),
			Model:   r.Model,
		})
	}
	p := &Pipeline{opts: opts, passes: passes,
		stagedInputs:  map[PassName][]PassInputFile{},
		invocationSeq: map[PassName]int{},
	}
	if opts.RepoPath != "" {
		p.statePath = DefaultStatePath(opts.RepoPath)
	}
	return p
}

// Snapshot returns a deep copy of the current per-pass states plus the
// derived overall state. Safe for concurrent use by HTTP handlers.
func (p *Pipeline) Snapshot() PipelineStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]PassState, len(p.passes))
	copy(out, p.passes)
	return PipelineStatus{
		Overall:   overallOf(out),
		Passes:    out,
		UpdatedAt: time.Now().UTC(),
		DiffHash:  p.diffHash,
		RunID:     p.snapshot.RunID,
	}
}

// Running reports whether a pass is currently executing.
func (p *Pipeline) Running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.passes {
		if s.Status == PassRunning {
			return true
		}
	}
	return false
}

// overallOf derives the pipeline state: running while any pass runs (a
// failed sibling must not mask in-flight work), done only when every pass
// is done, failed when something failed and nothing still runs, running
// while work remains after a completed prefix, idle when nothing was ever
// attempted, else pending.
func overallOf(passes []PassState) PassStatus {
	failed, running, done, attempted := false, false, 0, false
	for _, s := range passes {
		if s.Attempt > 0 {
			attempted = true
		}
		switch s.Status {
		case PassFailed:
			failed = true
		case PassRunning:
			running = true
		case PassDone:
			done++
		}
	}
	switch {
	case running:
		return PassRunning
	case done == len(passes):
		return PassDone
	case failed:
		return PassFailed
	case done > 0:
		return PassRunning
	case attempted:
		return PassPending
	default:
		return PassIdle
	}
}

// FormatDuration renders a duration the way the CLI and UI show per-pass
// timings: "850ms", "12s", "3m41s".
func FormatDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	s := int(d.Round(time.Second).Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%ds", s/60, s%60)
}
