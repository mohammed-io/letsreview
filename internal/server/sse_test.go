package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// --- SSE frame plumbing -----------------------------------------------------

// sseFrame is one parsed Server-Sent Events frame; heartbeat comments
// (": ping") surface as isPing with a zero id.
type sseFrame struct {
	id     uint64
	event  string
	data   string
	isPing bool
}

// nextSSEFrame blocks until one complete frame (terminated by a blank line)
// has been read.
func nextSSEFrame(t *testing.T, r *bufio.Reader) (sseFrame, error) {
	t.Helper()
	var f sseFrame
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return f, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if f.event == "" && f.data == "" && !f.isPing {
				continue // stray separator
			}
			return f, nil
		}
		switch {
		case strings.HasPrefix(line, ":"):
			f.isPing = true
		case strings.HasPrefix(line, "id: "):
			f.id, _ = strconv.ParseUint(strings.TrimPrefix(line, "id: "), 10, 64)
		case strings.HasPrefix(line, "event: "):
			f.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			f.data += strings.TrimPrefix(line, "data: ")
		}
	}
}

// startStreamServer serves the app on a spare ephemeral port with a bare
// http.Server (no global timeouts, so frame pacing is fully the handler's).
func startStreamServer(t *testing.T, app *Server) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: app.Handler()}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return "http://" + ln.Addr().String()
}

// openStream connects to the project's SSE stream, optionally carrying a
// Last-Event-ID like a reconnecting EventSource would.
func openStream(t *testing.T, base, projectID, lastEventID string) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+scopedPath(projectID, "/change-stack/pipeline/stream"), nil)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect stream: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("stream content-type %q", ct)
	}
	return resp, bufio.NewReader(resp.Body)
}

// disconnect closes one stream connection the way a dropped EventSource
// does (transport teardown, not an in-protocol close).
func disconnect(_ *testing.T, resp *http.Response) { _ = resp.Body.Close() }

// --- fake runners ------------------------------------------------------------

// Canned pass payloads (same shapes the shell-script fakes emit; the
// response parser accepts bare JSON too).
const (
	sseLayersBody    = `{"layers":[{"title":"Pipe layer","description":"d","files":[{"id":"file-1"}]}]}`
	sseDescribeBody  = `{"files":[{"id":"file-1","summary":"s","summaries":[{"lines":[1,2],"severity":"low","text":"t"}]}],"summary":"Pipe changes. Nothing risky."}`
	sseEmptyPass     = `{"schemaVersion":2,"candidates":[],"empty":true}`
	sseEmptyDiagrams = `{"diagrams":[],"empty":true}`
)

type fakeRunner struct{ body string }

func (f fakeRunner) Run(context.Context, string) (string, error) { return f.body, nil }

// failRunner always fails its pass.
type failRunner struct{ err error }

func (f failRunner) Run(context.Context, string) (string, error) { return "", f.err }

// gatedRunner blocks its pass until the gate closes, so tests control the
// transition order precisely.
type gatedRunner struct {
	gate chan struct{}
	body string
}

func newGated(body string) *gatedRunner { return &gatedRunner{gate: make(chan struct{}), body: body} }

func (g *gatedRunner) Run(ctx context.Context, _ string) (string, error) {
	select {
	case <-g.gate:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	return g.body, nil
}

// execPasses builds per-pass fakes; nil entries fall back to instant runs.
func execPasses(layers, describe, security, review layergen.AgentRunner) map[layergen.PassName]layergen.AgentRunner {
	pick := func(r layergen.AgentRunner, fallback string) layergen.AgentRunner {
		if r != nil {
			return r
		}
		return fakeRunner{body: fallback}
	}
	return map[layergen.PassName]layergen.AgentRunner{
		layergen.PassLayers:   pick(layers, sseLayersBody),
		layergen.PassDescribe: pick(describe, sseDescribeBody),
		layergen.PassSecurity: pick(security, sseEmptyPass),
		layergen.PassReview:   pick(review, sseEmptyPass),
		layergen.PassDiagrams: fakeRunner{body: sseEmptyDiagrams},
	}
}

// waitForRecordedPass polls the newest run row until the named pass is
// recorded with the wanted status in the persisted passes JSON.
func waitForRecordedPass(t *testing.T, app *Server, pass, status string) store.PipelineRun {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		run := newestRun(t, app)
		var recorded []store.PassState
		if err := json.Unmarshal(run.Passes, &recorded); err == nil {
			for _, p := range recorded {
				if p.Name == pass && p.Status == status {
					return run
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for recorded pass %s=%s (row state=%q err=%q passes=%s)", pass, status, run.State, run.ErrorMessage, run.Passes)
			}
		} else if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for recorded pass %s=%s (row state=%q passes=%q err=%v)", pass, status, run.State, run.Passes, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// --- tests -------------------------------------------------------------------

// TestPipelineStreamSnapshotPassDoneOrdering connects to the raw stream
// BEFORE a run starts (the snapshot reports idle and the stream holds),
// then drives a successful run: snapshot -> >=1 pass event -> done
// (successful), after which the server closes the stream.
func TestPipelineStreamSnapshotPassDoneOrdering(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	resp, rd := openStream(t, base, projectID, "")
	defer disconnect(t, resp)

	first, err := nextSSEFrame(t, rd)
	if err != nil {
		t.Fatalf("read first frame: %v", err)
	}
	if first.event != "snapshot" {
		t.Fatalf("expected snapshot first, got %q", first.event)
	}
	var snap layergen.PipelineStatus
	if err := json.Unmarshal([]byte(first.data), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.Overall != layergen.PassIdle {
		t.Fatalf("expected idle snapshot before any run, got %q", snap.Overall)
	}

	if _, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(nil, nil, nil, nil),
	}); err != nil {
		t.Fatalf("start pipeline: %v", err)
	}

	// Every frame must carry a monotonic id; count pass events; stop at done.
	passEvents := 0
	lastID := first.id
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := nextSSEFrame(t, rd)
		if err != nil {
			t.Fatalf("read frame after %d pass events: %v", passEvents, err)
		}
		if f.id <= lastID {
			t.Fatalf("non-monotonic id %d after %d", f.id, lastID)
		}
		lastID = f.id
		switch f.event {
		case "pass":
			passEvents++
			var ev ssePassPayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode pass event: %v", err)
			}
			if ev.Pass.Status != layergen.PassDone && ev.Pass.Status != layergen.PassFailed {
				t.Fatalf("pass event with non-terminal status %q", ev.Pass.Status)
			}
			if ev.Overall == "" {
				t.Fatal("pass event without overall")
			}
		case "done":
			var ev sseDonePayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode done event: %v", err)
			}
			if ev.Status != "successful" {
				t.Fatalf("expected done(successful), got %q", ev.Status)
			}
			if passEvents < 1 {
				t.Fatal("done arrived without any pass event")
			}
			if ev.Snapshot.Overall != layergen.PassDone {
				t.Fatalf("done snapshot overall %q", ev.Snapshot.Overall)
			}
			// Terminal means the server closes: the next read must hit EOF.
			if _, err := nextSSEFrame(t, rd); err == nil {
				t.Fatal("stream stayed open after done")
			}
			return
		case "log":
			// Pass-log frames (QALAMIO-57) interleave with pass events:
			// full-log payloads for one pass of this run.
			var ev sseLogPayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode log event: %v", err)
			}
			switch ev.Pass {
			case "layers", "describe", "security", "review", "diagrams":
			default:
				t.Fatalf("log event with unknown pass %q", ev.Pass)
			}
		case "snapshot":
			t.Fatal("unexpected second snapshot mid-run")
		default:
			t.Fatalf("unexpected event %q", f.event)
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %d pass events (last id %d)", passEvents, lastID)
		}
	}
}

// TestPipelineStreamErroredTerminal drives a failing first pass: the stream
// must deliver the failed pass event and close after done(errored).
func TestPipelineStreamErroredTerminal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("parity with the other unix-only pipeline failure tests")
	}
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	resp, rd := openStream(t, base, projectID, "")
	defer disconnect(t, resp)

	if f, err := nextSSEFrame(t, rd); err != nil || f.event != "snapshot" {
		t.Fatalf("expected snapshot first (err=%v event=%q)", err, f.event)
	}

	_, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(failRunner{err: errors.New("layers exploded")}, nil, nil, nil),
	})
	if err != nil {
		t.Fatalf("start pipeline: %v", err)
	}

	deadline := time.Now().Add(30 * time.Second)
	var sawFailed bool
	for {
		f, err := nextSSEFrame(t, rd)
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		switch f.event {
		case "pass":
			var ev ssePassPayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode pass: %v", err)
			}
			if ev.Pass.Name == layergen.PassLayers {
				if ev.Pass.Status != layergen.PassFailed || ev.Pass.Error == "" {
					t.Fatalf("expected failed layers with error, got %+v", ev.Pass)
				}
				sawFailed = true
			}
		case "done":
			var ev sseDonePayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode done: %v", err)
			}
			if ev.Status != "errored" {
				t.Fatalf("expected done(errored), got %q", ev.Status)
			}
			if !sawFailed {
				t.Fatal("done(errored) without the failed pass event")
			}
			if _, err := nextSSEFrame(t, rd); err == nil {
				t.Fatal("stream stayed open after done(errored)")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for done(errored)")
		}
	}
}

// TestPipelineStreamHeartbeat integration-tests heartbeat delivery: with a
// shortened heartbeat the ": ping" comment line arrives within seconds and
// the stream stays open (no run, overall idle).
func TestPipelineStreamHeartbeat(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	app.pipelineEvents().setHeartbeat(100 * time.Millisecond)

	resp, rd := openStream(t, base, projectID, "")
	defer disconnect(t, resp)

	if f, err := nextSSEFrame(t, rd); err != nil || f.event != "snapshot" {
		t.Fatalf("expected snapshot first (err=%v event=%q)", err, f.event)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		f, err := nextSSEFrame(t, rd)
		if err != nil {
			t.Fatalf("stream broke while waiting for heartbeat: %v", err)
		}
		if f.isPing {
			return // heartbeat delivered, connection healthy
		}
		if time.Now().After(deadline) {
			t.Fatal("no heartbeat within 5s")
		}
	}
}

// TestPipelineStreamKeepsTransitionCommittedDuringSnapshotRead pins the
// reserve-before-read ordering behind the no-lost-transition contract: the
// stream draws its snapshot id BEFORE reading state, so a transition
// committed after that read carries an id above the snapshot's and is
// delivered — even though the snapshot it re-baselines with cannot contain
// it. Drawing the id after the read filtered exactly that frame and lost
// the transition.
func TestPipelineStreamKeepsTransitionCommittedDuringSnapshotRead(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	// Park the stream in the reserve-vs-read window: the hook fires right
	// after the id reservation, and the snapshot lock keeps the read itself
	// from completing until the test has committed a transition. The HTTP
	// connect runs in its own goroutine: the client only sees response
	// headers at the first frame write, which is parked behind the lock.
	reserved := make(chan struct{})
	sseAfterSnapshotIDReserve = func() { close(reserved) }
	t.Cleanup(func() { sseAfterSnapshotIDReserve = nil })

	app.Runner.LockState()
	type opened struct {
		resp *http.Response
		rd   *bufio.Reader
	}
	conn := make(chan opened, 1)
	go func() {
		resp, rd := openStream(t, base, projectID, "")
		conn <- opened{resp, rd}
	}()

	select {
	case <-reserved:
	case <-time.After(5 * time.Second):
		app.Runner.UnlockState()
		t.Fatal("stream never reserved its snapshot id before the parked read")
	}

	// Commit a pass transition while the snapshot is guaranteed stale: the
	// stream has not read state yet, so the snapshot it eventually serves
	// can never contain this transition — delivery is only possible via
	// the live frame.
	passID := app.pipelineEvents().publish(projectID, "pass", ssePassPayload{
		Pass:    layergen.PassState{Name: layergen.PassLayers, Title: "Layering", Status: layergen.PassDone},
		Overall: layergen.PassRunning,
	})
	app.Runner.UnlockState()

	o := <-conn
	resp, rd := o.resp, o.rd
	defer disconnect(t, resp)

	snap, err := nextSSEFrame(t, rd)
	if err != nil || snap.event != "snapshot" {
		t.Fatalf("expected snapshot first (err=%v event=%q)", err, snap.event)
	}
	frame, err := nextSSEFrame(t, rd)
	if err != nil {
		t.Fatalf("transition committed during the snapshot read was lost: %v", err)
	}
	if frame.event != "pass" {
		t.Fatalf("expected the committed pass transition, got %q id %d", frame.event, frame.id)
	}
	if frame.id != passID {
		t.Fatalf("expected the committed frame id %d, got %d", passID, frame.id)
	}
	if frame.id <= snap.id {
		t.Fatalf("committed transition id %d must exceed snapshot id %d", frame.id, snap.id)
	}
}

// TestSSEFramePushesWriteDeadline unit-tests the WriteTimeout interplay:
// every frame AND heartbeat must push the per-connection write deadline
// forward (~75s), which is what lets a stream outlive the server's 60s
// WriteTimeout.
func TestSSEFramePushesWriteDeadline(t *testing.T) {
	dw := &deadlineCapture{ResponseWriter: noopResponseWriter{}}
	rc := http.NewResponseController(dw)

	before := time.Now()
	for _, frame := range []struct {
		event string
		id    uint64
		data  string
	}{
		{"snapshot", 1, `{}`},
		{"pass", 2, `{}`},
		{"", 0, ""}, // heartbeat
	} {
		if err := sseWriteFrame(dw, rc, frame.event, frame.id, []byte(frame.data)); err != nil {
			t.Fatalf("frame %q: %v", frame.event, err)
		}
	}

	if len(dw.deadlines) != 3 {
		t.Fatalf("expected one deadline push per write, got %d", len(dw.deadlines))
	}
	prev := before
	for i, d := range dw.deadlines {
		if !d.After(before.Add(sseWriteGrace - time.Second)) {
			t.Fatalf("push %d only reached %v (want ~%v after %v)", i, d, sseWriteGrace, before)
		}
		if !d.After(prev) {
			t.Fatalf("push %d did not move forward (prev %v)", i, prev)
		}
		prev = d
	}
	// Heartbeat frames are comment lines; the wire keeps them invisible.
	if got := dw.written[len(dw.written)-1]; got != ": ping\n\n" {
		t.Fatalf("heartbeat frame %q", got)
	}
}

// deadlineCapture records SetWriteDeadline calls (what ResponseController
// resolves through the Unwrap-enabled writer chain).
type deadlineCapture struct {
	http.ResponseWriter
	deadlines []time.Time
	written   []string
}

func (w *deadlineCapture) SetWriteDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func (w *deadlineCapture) Write(p []byte) (int, error) {
	w.written = append(w.written, string(p))
	return len(p), nil
}

type noopResponseWriter struct{}

func (noopResponseWriter) Header() http.Header         { return http.Header{} }
func (noopResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (noopResponseWriter) WriteHeader(int)             {}

// TestPipelineStreamUnknownProject404 locks the per-project boundary down:
// an unknown project answers 404 before any stream byte is written.
func TestPipelineStreamUnknownProject404(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/projects/nope/change-stack/pipeline/stream", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatal("stream headers must not be committed before the project check")
	}
}

// TestPipelineStreamReconnectReplaysPersistedPasses proves the Last-Event-ID
// reconnect path: a client that drops mid-run reconnects, receives the
// transitions it missed (from the persisted passes JSON, flagged isReplay)
// plus an exact snapshot — no gap — and then live events continue.
func TestPipelineStreamReconnectReplaysPersistedPasses(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	// describe and security are gated; layers and review land immediately.
	gateDescribe := newGated(sseDescribeBody)
	gateSecurity := newGated(sseEmptyPass)
	if _, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(nil, gateDescribe, gateSecurity, fakeRunner{body: sseEmptyPass}),
	}); err != nil {
		t.Fatalf("start pipeline: %v", err)
	}

	resp1, rd1 := openStream(t, base, projectID, "")
	lastID := uint64(0)
	deadline := time.Now().Add(30 * time.Second)
	for {
		f, err := nextSSEFrame(t, rd1)
		if err != nil {
			t.Fatalf("stream1 read: %v", err)
		}
		if f.event == "snapshot" {
			continue
		}
		if f.id > lastID {
			lastID = f.id
		}
		var ev ssePassPayload
		if f.event == "pass" {
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode pass: %v", err)
			}
			if ev.Pass.Name == layergen.PassLayers {
				break // client has seen layers; describe/security still gated
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for layers pass event")
		}
	}
	// Client drops mid-run (describe/security still gated).
	if err := resp1.Body.Close(); err != nil {
		t.Fatalf("close stream1: %v", err)
	}

	// describe completes while NOBODY is watching.
	close(gateDescribe.gate)
	waitForRecordedPass(t, app, "describe", "done")

	// Reconnect with the Last-Event-ID an EventSource would resend.
	resp2, rd2 := openStream(t, base, projectID, strconv.FormatUint(lastID, 10))
	defer resp2.Body.Close()

	sawSnapshot := false
	securityReleased := false
	replayed := map[string]bool{}
	sawLiveSecurity := false
	deadline = time.Now().Add(30 * time.Second)
	for {
		f, err := nextSSEFrame(t, rd2)
		if err != nil {
			t.Fatalf("stream2 read: %v", err)
		}
		switch f.event {
		case "pass":
			var ev ssePassPayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode pass: %v", err)
			}
			if ev.IsReplay {
				replayed[string(ev.Pass.Name)] = true
			} else if ev.Pass.Name == layergen.PassSecurity {
				sawLiveSecurity = true
			}
		case "snapshot":
			sawSnapshot = true
			var snap layergen.PipelineStatus
			if err := json.Unmarshal([]byte(f.data), &snap); err != nil {
				t.Fatalf("decode snapshot: %v", err)
			}
			if !passStatusIs(snap, "describe", layergen.PassDone) {
				t.Fatalf("reconnect snapshot missing describe=done: %+v", snap.Passes)
			}
			// Advance the run so stream2 also observes a LIVE transition.
			if !securityReleased {
				securityReleased = true
				close(gateSecurity.gate)
			}
		case "done":
			if !replayed["describe"] {
				t.Fatalf("describe completion was never replayed: %v", replayed)
			}
			if !sawSnapshot {
				t.Fatal("reconnect never sent a snapshot")
			}
			if !sawLiveSecurity {
				t.Fatal("no live security pass event after reconnect")
			}
			var ev sseDonePayload
			if err := json.Unmarshal([]byte(f.data), &ev); err != nil {
				t.Fatalf("decode done: %v", err)
			}
			if ev.Status != "successful" {
				t.Fatalf("expected done(successful), got %q", ev.Status)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out after reconnect (replayed=%v liveSecurity=%v snapshot=%v)", replayed, sawLiveSecurity, sawSnapshot)
		}
	}
}

// TestPipelineStreamTerminalAtConnect covers the race where the run already
// finished before the client connects: snapshot + done(successful), then the
// server closes.
func TestPipelineStreamTerminalAtConnect(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	base := startStreamServer(t, app)
	projectID := onlyProjectID(t, app)

	if _, err := app.StartPipeline(context.Background(), projectID, layergen.Options{
		OutDir:  filepath.Join(t.TempDir(), "pipe"),
		Timeout: 30 * time.Second,
		Exec:    execPasses(nil, nil, nil, nil),
	}); err != nil {
		t.Fatalf("start pipeline: %v", err)
	}
	waitForRunState(t, app, store.RunSuccessful)

	resp, rd := openStream(t, base, projectID, "")
	defer resp.Body.Close()

	f1, err := nextSSEFrame(t, rd)
	if err != nil || f1.event != "snapshot" {
		t.Fatalf("expected snapshot (err=%v event=%q)", err, f1.event)
	}
	f2, err := nextSSEFrame(t, rd)
	if err != nil || f2.event != "done" {
		t.Fatalf("expected done after terminal snapshot (err=%v event=%q)", err, f2.event)
	}
	var ev sseDonePayload
	if err := json.Unmarshal([]byte(f2.data), &ev); err != nil {
		t.Fatalf("decode done: %v", err)
	}
	if ev.Status != "successful" {
		t.Fatalf("expected done(successful), got %q", ev.Status)
	}
	if _, err := nextSSEFrame(t, rd); err == nil {
		t.Fatal("stream stayed open after done at connect")
	}
}

func passStatusIs(snap layergen.PipelineStatus, name string, want layergen.PassStatus) bool {
	for _, p := range snap.Passes {
		if string(p.Name) == name {
			return p.Status == want
		}
	}
	return false
}
