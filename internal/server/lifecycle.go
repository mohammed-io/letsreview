package server

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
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

// ---- Host/Origin pinning (DNS-rebinding + cross-origin defense) ----

// The local server has no authentication: its API can read repo paths and
// apply review fixes, so anything that can reach the HTTP surface with a
// plausible request can act. Two headers decide whether a request may name
// this server at all:
//
//   - Host (every request): the DNS-rebinding defense. A malicious page
//     can point a hostname at 127.0.0.1 and read responses (DNS pinning
//     does not stop the request, only the read); such requests carry the
//     attacker's hostname in Host, never this server's address, so they
//     are 403'd before routing.
//   - Origin/Referer (POST/PATCH/PUT/DELETE only): the cross-origin
//     defense. Browsers attach Origin (and Referer) to cross-site
//     state-changing requests; headerless clients (curl, the CLI, the MCP
//     client) send neither and stay allowed.
//
// The check is deliberately strict about the port: only the bound host:port
// and the localhost alias are accepted.

// requestGuard validates Host and Origin/Referer against one bind target.
type requestGuard struct {
	bindHost string // lower-cased, no brackets ("127.0.0.1", "::1", "0.0.0.0")
	bindPort string
}

// newRequestGuard builds the guard for a server bound to bindHost:bindPort.
func newRequestGuard(bindHost, bindPort string) *requestGuard {
	return &requestGuard{
		bindHost: strings.ToLower(strings.Trim(bindHost, "[]")),
		bindPort: bindPort,
	}
}

// stateChanging reports whether the method can mutate server state — only
// these requests owe an Origin/Referer proof.
func stateChanging(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		return true
	default:
		return false
	}
}

// hostOK accepts exactly the Host values this server answers on: the bound
// host:port or the localhost alias. A port-less Host is only legal on the
// http default port (which browsers strip); a missing Host (HTTP/1.0) is
// rejected — no legitimate local client omits it.
func (g *requestGuard) hostOK(hostHeader string) bool {
	host, port, err := net.SplitHostPort(strings.TrimSpace(hostHeader))
	if err != nil {
		if g.bindPort != "80" {
			return false
		}
		host, port = strings.Trim(strings.TrimSpace(hostHeader), "[]"), "80"
	}
	return g.endpointOK(host, port)
}

// endpointOK compares one parsed (host, port) pair against the bind target.
// The localhost alias is always accepted so the UI and CLI can use
// http://localhost:<port> regardless of how the bind spelled its host.
func (g *requestGuard) endpointOK(host, port string) bool {
	if port != g.bindPort {
		return false
	}
	host = strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	return host == g.bindHost || host == "localhost"
}

// originOK requires every origin-bearing header on the request to name this
// server over http. Both headers are checked when both are present (a
// browser sends them consistently); an unparsable, non-http, or
// other-origin value — including the "null" origin — fails closed.
func (g *requestGuard) originOK(r *http.Request) bool {
	for _, name := range []string{"Origin", "Referer"} {
		v := strings.TrimSpace(r.Header.Get(name))
		if v == "" {
			continue // absent: headerless clients (curl, MCP) are allowed
		}
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "http" {
			return false
		}
		port := u.Port()
		if port == "" {
			if g.bindPort != "80" {
				return false
			}
			port = "80"
		}
		if !g.endpointOK(u.Hostname(), port) {
			return false
		}
	}
	return true
}

// withRequestGuards wraps next with the Host check on every request and the
// Origin/Referer check on state-changing ones, rejecting mismatches with
// 403 before the router runs.
func withRequestGuards(bindHost, bindPort string, next http.Handler) http.Handler {
	g := newRequestGuard(bindHost, bindPort)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !g.hostOK(r.Host) {
			writeError(w, http.StatusForbidden, fmt.Errorf("request host %q is not this server's address", r.Host))
			return
		}
		if stateChanging(r.Method) && !g.originOK(r) {
			writeError(w, http.StatusForbidden, fmt.Errorf("cross-origin %s rejected: Origin/Referer must be %s", r.Method, net.JoinHostPort(g.bindHost, g.bindPort)))
			return
		}
		next.ServeHTTP(w, r)
	})
}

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
	for id, set := range s.pipelineCancels {
		for entry := range set {
			entry.fn()
		}
		delete(s.pipelineCancels, id)
	}
}

// addPipelineCancelLocked registers one live run/retry context. The caller
// holds pipelineMu. Every live context gets its own entry in the project's
// set: a lone-pass retry runs next to its run's remaining passes, so a
// single per-project slot would orphan its previous owner and leave it
// running past shutdown.
func (s *Server) addPipelineCancelLocked(projectID string, entry *pipelineCancel) {
	set := s.pipelineCancels[projectID]
	if set == nil {
		set = make(map[*pipelineCancel]struct{})
		s.pipelineCancels[projectID] = set
	}
	set[entry] = struct{}{}
}

// releasePipelineCancel removes one run/retry's entry from the project's
// cancel set and cancels its context (a spent cancel call is a no-op, but
// it also releases the context's resources on the failure paths).
func (s *Server) releasePipelineCancel(projectID string, entry *pipelineCancel) {
	s.pipelineMu.Lock()
	if set := s.pipelineCancels[projectID]; set != nil {
		delete(set, entry)
		if len(set) == 0 {
			delete(s.pipelineCancels, projectID)
		}
	}
	s.pipelineMu.Unlock()
	entry.fn()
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
