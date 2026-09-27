package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/server/pipeline"
	"github.com/mohammed-io/letsreview/internal/store"
)

// Server-Sent Events stream of pipeline status (QALAMIO-30): one stream per
// project, fed by the pipeline adapter's existing OnPass hooks. The wire
// contract (also documented in HANDBOOK.md):
//
//	event: snapshot  — full PipelineStatus, the same JSON GET .../pipeline
//	                   serves; always the first event of a connection
//	event: pass      — one pass changed: {pass, overall, isReplay?}
//	event: done      — terminal: {status: successful|errored|ready, snapshot}
//	                   after which the server closes the stream
//
// Frames carry a monotonic id (one process-wide counter). Heartbeats are
// ": ping" comment lines every 15s, and every write pushes the
// per-connection write deadline forward (sseWriteGrace) so a stream
// outlives http.Server's 60s WriteTimeout — other routes keep theirs.
//
// Reconnect: EventSource re-sends the Last-Event-ID header. The server
// answers it by replaying every pass recorded finished in the run row's
// persisted passes JSON (isReplay: true), then a fresh snapshot — the
// client converges on exact state by construction, whether it merges only
// pass deltas or replaces state on snapshots. No replay table: the
// pipeline_runs row the adapter already writes is the only source.
const (
	// sseHeartbeatInterval keeps half-open connections detectable and the
	// write deadline pushed well past WriteTimeout (60s).
	sseHeartbeatInterval = 15 * time.Second
	// sseWriteGrace is the per-connection write deadline pushed forward on
	// every write; it must exceed WriteTimeout so a quiet-but-healthy
	// stream is never severed between heartbeats.
	sseWriteGrace = 75 * time.Second
	// sseSubscriberBuffer bounds one subscriber's event queue. A run emits
	// a handful of events; a full buffer means a wedged reader, and the
	// publish drops rather than stalling the pipeline goroutine (the
	// client's polling fallback and reconnect-snapshot cover the loss).
	sseSubscriberBuffer = 256
)

// sseMsg is one broker fan-out unit.
type sseMsg struct {
	event string
	id    uint64
	data  []byte
}

// pipelineBroker fans adapter transitions out to SSE subscribers, per
// project. Brokers live in a package-level registry keyed by *Server
// because the Server struct is frozen this wave (shared-file protocol);
// one entry per server process is the entire footprint.
type pipelineBroker struct {
	next  atomic.Uint64
	mu    sync.Mutex
	subs  map[string]map[chan sseMsg]struct{}
	heart time.Duration // heartbeat period; tests shorten it
}

// pipelineBrokers maps *Server -> *pipelineBroker.
var pipelineBrokers sync.Map

// pipelineEvents returns the server's broker, creating it on first use
// (lazy: projects without SSE traffic never build one).
func (s *Server) pipelineEvents() *pipelineBroker {
	if b, ok := pipelineBrokers.Load(s); ok {
		return b.(*pipelineBroker)
	}
	b := &pipelineBroker{
		subs:  make(map[string]map[chan sseMsg]struct{}),
		heart: sseHeartbeatInterval,
	}
	stored, _ := pipelineBrokers.LoadOrStore(s, b)
	return stored.(*pipelineBroker)
}

// subscribe registers a queue for the project's transitions.
func (b *pipelineBroker) subscribe(projectID string) chan sseMsg {
	ch := make(chan sseMsg, sseSubscriberBuffer)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs[projectID] == nil {
		b.subs[projectID] = make(map[chan sseMsg]struct{})
	}
	b.subs[projectID][ch] = struct{}{}
	return ch
}

// setHeartbeat overrides the heartbeat period (tests shorten it). Read by
// the stream handlers under the same lock, so a live connection never
// races the override.
func (b *pipelineBroker) setHeartbeat(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.heart = d
}

// heartbeatPeriod returns the current heartbeat period.
func (b *pipelineBroker) heartbeatPeriod() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heart
}

// unsubscribe removes one queue, dropping any buffered events with it.
func (b *pipelineBroker) unsubscribe(projectID string, ch chan sseMsg) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if set, ok := b.subs[projectID]; ok {
		delete(set, ch)
		if len(set) == 0 {
			delete(b.subs, projectID)
		}
	}
}

// publish fans one event out to the project's subscribers. Non-blocking:
// a subscriber that fell a full buffer behind loses the event (documented;
// snapshot-on-reconnect and the UI's polling fallback are the recovery).
// Returns the event id so handlers can discard frames superseded by the
// snapshot they just took.
func (b *pipelineBroker) publish(projectID, event string, payload any) uint64 {
	id := b.next.Add(1)
	data, err := json.Marshal(payload)
	if err != nil {
		return id
	}
	msg := sseMsg{event: event, id: id, data: data}
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[projectID] {
		select {
		case ch <- msg:
		default:
		}
	}
	return id
}

// ssePassPayload is one pass transition.
type ssePassPayload struct {
	Pass     layergen.PassState  `json:"pass"`
	Overall  layergen.PassStatus `json:"overall"`
	IsReplay bool                `json:"isReplay,omitempty"`
}

// sseLogPayload carries a pass's FULL captured log after a chunk landed —
// full frames, not deltas, so a client that joined mid-pass cannot lose a
// chunk and no offset bookkeeping is needed.
type sseLogPayload struct {
	Pass string `json:"pass"`
	Log  string `json:"log"`
}

// sseDonePayload closes the stream: terminal status plus the final
// snapshot (per-pass timings included, and per-pass error strings — the
// same exposure the polling endpoint has always had).
type sseDonePayload struct {
	Status   string                  `json:"status"`
	Snapshot layergen.PipelineStatus `json:"snapshot"`
}

// sseTerminalStatus maps a terminal overall to the done event's status;
// ok is false while a run is still active (running/pending) or idle.
func sseTerminalStatus(overall layergen.PassStatus) (status string, ok bool) {
	switch overall {
	case layergen.PassDone:
		return "successful", true
	case layergen.PassFailed:
		return "errored", true
	}
	return "", false
}

// ssePipeIsCurrent reports whether pipe is still the project's live
// pipeline: a retired run's late callbacks must not feed the stream of a
// newer run.
func (s *Server) ssePipeIsCurrent(projectID string, pipe *layergen.Pipeline) bool {
	return s.Runner.Live(projectID) == pipe
}

// ssePublishPassIfCurrent fans out one pass completion (called from the
// adapter's OnPass wrapper). OnPass must not block, so publish is
// non-blocking by construction.
func (s *Server) ssePublishPassIfCurrent(projectID string, pipe *layergen.Pipeline, ps layergen.PassState) {
	if !s.ssePipeIsCurrent(projectID, pipe) {
		return
	}
	overall := pipe.Snapshot().Overall
	s.pipelineEvents().publish(projectID, "pass", ssePassPayload{Pass: ps, Overall: overall})
}

// ssePublishRunDoneIfCurrent publishes the terminal event after a fresh
// StartPipeline run finished and its run row landed.
func (s *Server) ssePublishRunDoneIfCurrent(projectID string, pipe *layergen.Pipeline, runErr error) {
	if !s.ssePipeIsCurrent(projectID, pipe) {
		return
	}
	status := "successful"
	if runErr != nil {
		status = "errored"
	}
	s.pipelineEvents().publish(projectID, "done", sseDonePayload{
		Status:   status,
		Snapshot: s.Pipeline.Snapshot(projectID),
	})
}

// ssePublishRetryDoneIfCurrent publishes the terminal event after a retry
// goroutine finished, but only when the retry left the pipeline terminal —
// a lone-pass retry that landed while a sibling still runs is progress,
// not a terminal state, and the stream must stay open.
func (s *Server) ssePublishRetryDoneIfCurrent(projectID string, pipe *layergen.Pipeline) {
	if !s.ssePipeIsCurrent(projectID, pipe) {
		return
	}
	status, ok := sseTerminalStatus(pipe.Snapshot().Overall)
	if !ok {
		return
	}
	s.pipelineEvents().publish(projectID, "done", sseDonePayload{
		Status:   status,
		Snapshot: s.Pipeline.Snapshot(projectID),
	})
}

// ssePublishSkippedDone reports the empty-diff skip as a terminal ready
// event to any stream already connected for the project.
func (s *Server) ssePublishSkippedDone(projectID string) {
	s.pipelineEvents().publish(projectID, "done", sseDonePayload{
		Status:   "ready",
		Snapshot: s.Pipeline.Snapshot(projectID),
	})
}

// sseWriteFrame renders one SSE frame (or heartbeat comment) and pushes the
// per-connection write deadline forward before every write, so streams
// outlive http.Server.WriteTimeout while other routes keep theirs. One
// buffer, one Write: a frame is never torn.
func sseWriteFrame(w io.Writer, rc *http.ResponseController, event string, id uint64, data []byte) error {
	if rc != nil {
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteGrace))
	}
	var buf []byte
	if event == "" {
		buf = []byte(": ping\n\n") // heartbeat comment: invisible to EventSource consumers
	} else {
		buf = []byte(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", id, event, data))
	}
	_, err := w.Write(buf)
	return err
}

// sseAfterSnapshotIDReserve, when set, fires right after the pipeline
// stream reserved its snapshot id and before it reads the snapshot. Tests
// use it to inject ordering around the reserve-vs-read window — the exact
// seam of the no-lost-transition invariant.
var sseAfterSnapshotIDReserve func()

// projectPipelineStream serves GET /api/projects/{projectID}/change-stack/
// pipeline/stream. Unknown projects answer 404 before any stream byte.
func (s *Server) projectPipelineStream(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectID")
	if _, ok := s.project(projectID); !ok {
		writeError(w, http.StatusNotFound, errors.New("project not found"))
		return
	}

	broker := s.pipelineEvents()
	// Subscribe BEFORE reading the snapshot: an event landing between the
	// snapshot read and the subscription would otherwise be lost.
	ch := broker.subscribe(projectID)
	defer broker.unsubscribe(projectID, ch)

	rc := http.NewResponseController(w)
	// flush reports whether the frame actually reached the transport
	// (through the recover middleware's writer wrapper).
	flush := func() bool { return rc.Flush() == nil }
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")

	// Draw the snapshot's id BEFORE reading the snapshot — publish draws
	// its id before fanning out, so reserving here is the same ordering:
	// any frame committed after the read has an id above snapshotID and is
	// delivered, while frames below it are already inside the snapshot.
	// Reserving after the read would drop a transition that lands between
	// the read and the reservation (its id filters, its state is not in
	// the snapshot) — the exact loss the no-lost-transition contract
	// forbids.
	snapshotID := broker.next.Add(1)
	if sseAfterSnapshotIDReserve != nil {
		sseAfterSnapshotIDReserve()
	}
	snapshot := s.Pipeline.Snapshot(projectID)
	snapData, err := json.Marshal(snapshot)
	if err != nil {
		return
	}

	// Reconnect: Last-Event-ID replays every pass the persisted run row
	// records as finished (the persisted-JSON-vs-snapshot diff), flagged
	// isReplay. Applying them is idempotent; the snapshot after them
	// re-baselines exact state, so no transition can be missed even when
	// the exact set the client already saw is unknowable.
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		for _, p := range s.sseReplayPasses(projectID) {
			data, err := json.Marshal(ssePassPayload{Pass: p, Overall: snapshot.Overall, IsReplay: true})
			if err != nil {
				continue
			}
			if err := sseWriteFrame(w, rc, "pass", broker.next.Add(1), data); err != nil {
				return
			}
		}
	}
	if err := sseWriteFrame(w, rc, "snapshot", snapshotID, snapData); err != nil || !flush() {
		return
	}

	// Already terminal (or nothing to wait for): close after done so the
	// client's stream state machine finishes deterministically.
	if status, ok := sseTerminalStatus(snapshot.Overall); ok {
		if err := sseWriteFrame(w, rc, "done", broker.next.Add(1), mustJSON(sseDonePayload{Status: status, Snapshot: snapshot})); err != nil || !flush() {
			return
		}
		return
	}

	heartbeat := time.NewTicker(broker.heartbeatPeriod())
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done(): // client disconnect
			return
		case msg := <-ch:
			if msg.id <= snapshotID {
				continue // superseded by the snapshot above
			}
			if err := sseWriteFrame(w, rc, msg.event, msg.id, msg.data); err != nil || !flush() {
				return
			}
			if msg.event == "done" {
				return // terminal: server closes the stream
			}
		case <-heartbeat.C:
			if err := sseWriteFrame(w, rc, "", 0, nil); err != nil || !flush() {
				return
			}
		}
	}
}

// sseReplayPasses reads the finished passes from the newest pipeline_runs
// row — the persisted passes JSON the adapter maintains after every
// completion. No row or no finished passes replays nothing (a fresh
// snapshot still re-baselines the client).
func (s *Server) sseReplayPasses(projectID string) []layergen.PassState {
	runs, err := s.store.db.ListRuns(projectID, 1)
	if err != nil || len(runs) == 0 {
		return nil
	}
	var recorded []store.PassState
	if err := json.Unmarshal(runs[0].Passes, &recorded); err != nil {
		return nil
	}
	var out []layergen.PassState
	for _, p := range recorded {
		if p.Status == "done" || p.Status == "failed" {
			out = append(out, pipeline.WirePass(p))
		}
	}
	return out
}

// mustJSON marshals a payload that cannot fail (structs of plain fields).
func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return data
}
