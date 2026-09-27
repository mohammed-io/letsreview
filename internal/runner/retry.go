package runner

import (
	"context"
	"errors"
	"fmt"

	"github.com/mohammed-io/letsreview/internal/layergen"
)

// PassBusyError rejects a whole-pipeline retry while one of its passes is
// still running: Pass carries the running pass's display title (pre-quoted
// as the conflict body shows it), or "another pass" when the snapshot
// carries no running title.
type PassBusyError struct {
	Pass string
}

func (e *PassBusyError) Error() string {
	return fmt.Sprintf("retry unavailable while %s is still running", e.Pass)
}

// TargetPassBusyError rejects a lone-pass retry whose target pass is
// itself still running.
type TargetPassBusyError struct {
	Pass layergen.PassName
}

func (e *TargetPassBusyError) Error() string {
	return fmt.Sprintf("retry unavailable while %q is still running", string(e.Pass))
}

// RetryFrom re-runs a tail of passes from the first unfinished one — the
// Generate-button path for a live pipeline. It needs the whole pipeline
// idle and refuses with *PassBusyError (carrying the running pass's
// display title) otherwise; *TargetPassBusyError never applies here.
// ErrDraining reports shutdown.
func (m *Manager) RetryFrom(ctx context.Context, projectID string) error {
	m.mu.Lock()
	pipe, ok := m.pipes[projectID]
	m.mu.Unlock()
	if !ok {
		return ErrNoLiveRun
	}
	// Resume-from-first-unfinished re-runs a tail of passes, so it
	// still needs the whole pipeline idle.
	if pipe.Running() {
		running := "another pass"
		for _, p := range pipe.Snapshot().Passes {
			if p.Status == layergen.PassRunning {
				running = `"` + p.Title + `"`
				break
			}
		}
		return &PassBusyError{Pass: running}
	}
	return m.runRetry(projectID, pipe, func(ctx context.Context) (layergen.Outcome, error) {
		return pipe.Retry(ctx, "")
	})
}

// RetryPass re-runs exactly one pass against the run's immutable snapshot,
// even while a different pass is still running. Only the target pass
// itself being live rejects the request (*TargetPassBusyError). ErrDraining
// reports shutdown.
func (m *Manager) RetryPass(ctx context.Context, projectID string, pass layergen.PassName) error {
	m.mu.Lock()
	pipe, ok := m.pipes[projectID]
	m.mu.Unlock()
	if !ok {
		return ErrNoLiveRun
	}
	for _, p := range pipe.Snapshot().Passes {
		if p.Name == pass && p.Status == layergen.PassRunning {
			return &TargetPassBusyError{Pass: pass}
		}
	}
	return m.runRetry(projectID, pipe, func(ctx context.Context) (layergen.Outcome, error) {
		outcome, err := pipe.RetryPass(ctx, pass)
		if err != nil && !errors.Is(err, layergen.ErrPassRunning) {
			m.log.Error("retry pass", "pass", pass, "err", err)
		}
		return outcome, err
	})
}

// runRetry executes a retry on a manager-owned cancelable context and
// publishes the result — the same lifecycle as a fresh Start: graceful
// shutdown cancels the context (layergen kills the harness process group)
// and waits for the goroutine before the store closes. A nil error means
// the retry was admitted (ErrDraining while shutting down).
func (m *Manager) runRetry(projectID string, pipe *layergen.Pipeline, retry func(ctx context.Context) (layergen.Outcome, error)) error {
	retryCtx, cancel := context.WithCancel(context.Background())
	entry := &cancelEntry{fn: cancel}
	// One critical section decides admission AND reachability: draining
	// refuses the retry, and the registered entry is what CancelAll
	// cancels — no window where a goroutine is tracked but its context
	// is unreachable. The entry joins the project's cancel SET instead
	// of replacing it: a lone-pass retry legitimately runs next to its
	// run's remaining passes, and overwriting the slot would leave the
	// run's own context uncancellable at shutdown.
	m.mu.Lock()
	if m.draining {
		m.mu.Unlock()
		cancel()
		return ErrDraining
	}
	m.wg.Add(1)
	m.addCancelLocked(projectID, entry)
	// A retry re-runs against the ORIGINAL run's snapshot without
	// creating a row: its refreshed content persists under that run's
	// row.
	retryRowID := m.rowIDs[projectID]
	m.mu.Unlock()
	go func() {
		defer m.wg.Done()
		outcome, err := retry(retryCtx)
		m.releaseCancel(projectID, entry)
		m.pipelineFinished(projectID, retryRowID, pipe, outcome.Result, err)
		if m.current(projectID, pipe) && m.deps.OnRetryDone != nil {
			m.deps.OnRetryDone(projectID)
		}
	}()
	return nil
}
