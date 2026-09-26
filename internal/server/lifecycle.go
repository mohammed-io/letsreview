package server

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/mohammed-io/letsreview/internal/store"
)

// HTTP server timeouts. The UI polls every 2s, so generous limits cost
// nothing: slow request headers (slowloris-style) are cut off after 5s, a
// full request must land within 30s, responses have a minute, and idle
// keep-alive connections are reaped after two minutes.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 60 * time.Second
	idleTimeout       = 120 * time.Second
	// drainTimeout bounds in-flight request draining once the server is
	// asked to shut down; `letsreview stop` waits longer than this before
	// resorting to SIGKILL.
	drainTimeout = 5 * time.Second
	// pipelineWaitTimeout bounds how long shutdown waits for background
	// pipeline goroutines to record their terminal run rows before the
	// caller closes the store.
	pipelineWaitTimeout = 5 * time.Second
)

// newHTTPServer builds the process's HTTP server with explicit timeouts —
// without them a single stuck client (or a half-open connection) pins a
// goroutine and file descriptor forever.
func newHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}

// withRecover turns a panicking /api/* handler into a JSON 500: the web UI
// polls every 2s and must see an error it can render, not a dropped
// connection. Non-API paths re-panic, keeping net/http's default behavior
// (log + close the connection). Every recovered panic is logged with its
// stack.
func withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			rec := recover()
			if rec == nil || rec == http.ErrAbortHandler {
				return
			}
			slog.Error("panic serving request",
				"method", r.Method,
				"path", r.URL.Path,
				"panic", rec,
				"stack", string(debug.Stack()))
			if !strings.HasPrefix(r.URL.Path, "/api/") {
				// net/http's own recovery (log + connection close) is the
				// documented behavior for non-API routes.
				panic(rec)
			}
			if !sw.wroteHeader {
				writeError(sw, http.StatusInternalServerError, fmt.Errorf("internal server error"))
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// statusWriter remembers whether the handler already committed a response,
// so the panic path knows when a 500 can still be written.
type statusWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *statusWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

// Unwrap exposes the underlying writer so http.ResponseController can reach
// per-connection controls (SetWriteDeadline keeps SSE streams alive past
// the server's WriteTimeout).
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// orphanRunMessage is the error message recorded on pipeline runs found
// still marked 'running' when a server boots: their owning process is gone
// (crash or kill -9) and they will never finish. The UI renders the row as
// a failed run with this message instead of spinning forever.
const orphanRunMessage = "interrupted by server restart"

// recoverOrphanRuns flips pipeline_runs rows in state 'running' to
// 'errored' at boot. It is a raw-SQL repair (the same seam as the store's
// other list/delete helpers) rather than UpdatePipelineRunState: the store
// state machine only transitions a run from the live process that owns it,
// and by definition nobody owns these rows anymore. Timestamps and pid=0
// match the state machine's errored edge.
func recoverOrphanRuns(db *store.DB) {
	res, err := db.Exec(`
		UPDATE pipeline_runs SET
			state = 'errored',
			error_message = ?,
			pid = 0,
			errored_at = ?
		WHERE state = 'running'
	`, orphanRunMessage, time.Now().UTC().Unix())
	if err != nil {
		Log.Error("recover orphan pipeline runs", "err", err)
		return
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		Log.Info("marked interrupted pipeline runs as errored", "count", n)
	}
}

// cancelPipelines cancels every live pipeline context. layergen kills each
// harness's whole process group when its context fires, so this — not
// process chasing — is what keeps agent subprocesses from outliving the
// server. Also flips the server to draining: no new pipelines or retries
// may start while shutdown is in flight.
func (s *Server) cancelPipelines() {
	s.pipelineMu.Lock()
	defer s.pipelineMu.Unlock()
	s.draining = true
	for id, cancel := range s.pipelineCancels {
		cancel.fn()
		delete(s.pipelineCancels, id)
	}
}

// waitPipelines blocks until every tracked background pipeline goroutine
// has returned (so terminal pipeline_runs writes land before the store
// closes) or the timeout fires. cancelPipelines sets draining first, so no
// goroutine can join the group after Wait starts.
func (s *Server) waitPipelines(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		s.pipelineWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		Log.Warn("shutdown proceeding with pipeline goroutines still finishing")
	}
}

// trackPipelineGoroutine registers one background goroutine that writes
// pipeline state, refusing while the server is draining. The bool reports
// whether the goroutine was admitted (callers skip spawning otherwise).
func (s *Server) trackPipelineGoroutine() bool {
	s.pipelineMu.Lock()
	defer s.pipelineMu.Unlock()
	if s.draining {
		return false
	}
	s.pipelineWG.Add(1)
	return true
}

// pipelineDone marks a tracked goroutine finished.
func (s *Server) pipelineDone() {
	s.pipelineWG.Done()
}
