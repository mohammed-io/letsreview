package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// createSession seeds one session row with the given id and returns the id.
func createSession(t *testing.T, db *DB, projectID string, branchID int64, id string) string {
	t.Helper()
	if _, err := db.CreateSession(Session{
		ID:        id,
		ProjectID: projectID,
		BranchID:  branchID,
		Title:     "seeded " + id,
		CreatedAt: base,
	}); err != nil {
		t.Fatalf("seed session %s: %v", id, err)
	}
	return id
}

// addComment seeds one comment with the given id anchored to the session
// and returns the id.
func addComment(t *testing.T, db *DB, id, sessionID, projectID, body string, createdAt time.Time) string {
	t.Helper()
	if _, err := db.AddComment(Comment{
		ID:        id,
		SessionID: sessionID,
		ProjectID: projectID,
		FilePath:  "a.go",
		StartLine: 1,
		EndLine:   2,
		Body:      body,
		CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("seed comment %s: %v", id, err)
	}
	return id
}

func TestSessionRoundTripDefaultsAndDiffUpdate(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/sessions", "main")

	want := Session{
		ID:        "sess-full",
		ProjectID: pid,
		BranchID:  bid,
		Title:     "Fix login flake",
		Mode:      SessionModeRefs,
		BaseRef:   "main",
		HeadRef:   "feature",
		Diff:      "--- a/x.go\n+++ b/x.go\n@@ -1,1 +1,2 @@\n",
		Summary:   "one hunk touched error handling",
		Stats:     map[string]int{"files": 1, "hunks": 2},
		Meta:      map[string]string{"agent": "on"},
		CreatedAt: base,
	}
	got, err := db.CreateSession(want)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if !got.CreatedAt.Equal(base) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, base)
	}
	round, err := db.GetSession("sess-full")
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if !reflect.DeepEqual(round, want) {
		t.Fatalf("round trip = %+v, want %+v", round, want)
	}

	// Defaults: empty mode → working, nil maps → empty JSON objects, zero
	// created_at → now.
	def, err := db.CreateSession(Session{ID: "sess-def", ProjectID: pid, BranchID: bid})
	if err != nil {
		t.Fatalf("create default session: %v", err)
	}
	if def.Mode != SessionModeWorking {
		t.Fatalf("default Mode = %q, want %q", def.Mode, SessionModeWorking)
	}
	if def.Stats == nil || def.Meta == nil || len(def.Stats) != 0 || len(def.Meta) != 0 {
		t.Fatalf("default Stats/Meta = %+v/%+v, want empty non-nil maps", def.Stats, def.Meta)
	}
	if def.CreatedAt.IsZero() {
		t.Fatal("default CreatedAt not stamped")
	}
	defBack, err := db.GetSession("sess-def")
	if err != nil {
		t.Fatalf("get default session: %v", err)
	}
	if defBack.Mode != SessionModeWorking || len(defBack.Stats) != 0 || len(defBack.Meta) != 0 {
		t.Fatalf("persisted defaults = %+v, want working mode with empty maps", defBack)
	}
	if !defBack.CreatedAt.Equal(def.CreatedAt) {
		t.Fatalf("persisted CreatedAt = %v, want %v", defBack.CreatedAt, def.CreatedAt)
	}

	// Diff identity update.
	if err := db.UpdateSessionDiff("sess-full", "new diff", "v1.2", "v1.3"); err != nil {
		t.Fatalf("update session diff: %v", err)
	}
	after, err := db.GetSession("sess-full")
	if err != nil {
		t.Fatalf("get session after diff update: %v", err)
	}
	if after.Diff != "new diff" || after.BaseRef != "v1.2" || after.HeadRef != "v1.3" {
		t.Fatalf("diff update = %q/%q/%q, want new diff/v1.2/v1.3",
			after.Diff, after.BaseRef, after.HeadRef)
	}

	// List is newest-first; the default session (stamped now) outranks the
	// one pinned at base.
	sessions, err := db.ListSessions(pid)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("ListSessions len = %d, want 2", len(sessions))
	}
	if sessions[0].ID != "sess-def" || sessions[1].ID != "sess-full" {
		t.Fatalf("ListSessions order = %s,%s, want sess-def,sess-full",
			sessions[0].ID, sessions[1].ID)
	}

	// Delete removes the row; the other session is untouched.
	if err := db.DeleteSession("sess-def"); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := db.GetSession("sess-def"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSession after delete = %v, want ErrNotFound", err)
	}
	if n := mustCount(t, db, `SELECT COUNT(*) FROM sessions`); n != 1 {
		t.Fatalf("sessions left = %d, want 1", n)
	}
}

func TestCreateSessionRejectsEmptyID(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/sess-id", "main")
	if _, err := db.CreateSession(Session{ProjectID: pid, BranchID: bid}); err == nil {
		t.Fatal("CreateSession with empty id succeeded, want error")
	}
}

func TestCommentsLifecycleOrderingAndResolve(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/comments", "main")
	sid := createSession(t, db, pid, bid, "sess-c")

	// All three comments carry the identical created_at: ListComments must
	// keep insertion order because same-second ties break on the implicit
	// rowid (insertion order), not on the text primary key.
	for i, body := range []string{"first", "second", "third"} {
		c := Comment{
			ID:         "c-" + body,
			SessionID:  sid,
			ProjectID:  pid,
			BranchID:   bid,
			BranchName: "main",
			FilePath:   "a.go",
			StartLine:  10 + i,
			EndLine:    12 + i,
			Body:       body,
			CreatedAt:  base, // identical on purpose: same-second inserts
		}
		if body == "third" {
			c.Source = "" // default to human
		} else {
			c.Source = CommentSourceAgent
		}
		if _, err := db.AddComment(c); err != nil {
			t.Fatalf("add comment %s: %v", c.ID, err)
		}
	}

	got, err := db.ListComments(sid)
	if err != nil {
		t.Fatalf("list comments: %v", err)
	}
	wantOrder := []string{"c-first", "c-second", "c-third"}
	if len(got) != len(wantOrder) {
		t.Fatalf("ListComments len = %d, want %d", len(got), len(wantOrder))
	}
	for i, wantID := range wantOrder {
		if got[i].ID != wantID {
			t.Fatalf("ListComments[%d] = %s, want %s (rowid must break created_at ties)",
				i, got[i].ID, wantID)
		}
		if !got[i].CreatedAt.Equal(base) {
			t.Fatalf("ListComments[%d].CreatedAt = %v, want %v", i, got[i].CreatedAt, base)
		}
	}
	if got[2].Source != CommentSourceHuman {
		t.Fatalf("empty source stored as %q, want %q", got[2].Source, CommentSourceHuman)
	}

	// Resolve the middle one.
	at := base.Add(30 * time.Second)
	if err := db.ResolveComment("c-second", at); err != nil {
		t.Fatalf("resolve comment: %v", err)
	}
	resolved, err := db.GetComment("c-second")
	if err != nil {
		t.Fatalf("get resolved comment: %v", err)
	}
	if !resolved.Resolved {
		t.Fatal("comment not marked resolved")
	}
	if resolved.ResolvedAt == nil || !resolved.ResolvedAt.Equal(at) {
		t.Fatalf("ResolvedAt = %v, want %v", resolved.ResolvedAt, at)
	}

	un, err := db.ListUnresolvedComments(sid)
	if err != nil {
		t.Fatalf("list unresolved: %v", err)
	}
	if len(un) != 2 || un[0].ID != "c-first" || un[1].ID != "c-third" {
		t.Fatalf("unresolved = %+v, want [c-first c-third]", un)
	}

	// Delete removes the row exactly once.
	if err := db.DeleteComment("c-first"); err != nil {
		t.Fatalf("delete comment: %v", err)
	}
	if err := db.DeleteComment("c-first"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
	left, err := db.ListComments(sid)
	if err != nil {
		t.Fatalf("list comments after delete: %v", err)
	}
	if len(left) != 2 || left[0].ID != "c-second" || left[1].ID != "c-third" {
		t.Fatalf("comments after delete = %+v, want [c-second c-third]", left)
	}
}

func TestListCommentsByProjectNewestFirst(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/history", "main")
	s1 := createSession(t, db, pid, bid, "sess-1")
	s2 := createSession(t, db, pid, bid, "sess-2")

	addComment(t, db, "c-old", s1, pid, "old", base)
	addComment(t, db, "c-new", s2, pid, "new", base.Add(10*time.Second))

	got, err := db.ListCommentsByProject(pid)
	if err != nil {
		t.Fatalf("list comments by project: %v", err)
	}
	if len(got) != 2 || got[0].ID != "c-new" || got[1].ID != "c-old" {
		t.Fatalf("by project = %+v, want [c-new c-old]", got)
	}

	// Another project sees nothing.
	otherID, _, err := db.UpsertProject("/repos/other", "main", ProjectActive)
	if err != nil {
		t.Fatalf("seed other project: %v", err)
	}
	if n, err := db.ListCommentsByProject(otherID); err != nil || len(n) != 0 {
		t.Fatalf("other project comments = %+v err=%v, want none", n, err)
	}
}

func TestSummariesAnchorsAndDefaults(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/summaries", "main")
	runRow := seedRun(t, db, pid, bid, "cccc0001", base)

	first, err := db.AddSummary(Summary{
		PipelineRunID: runRow,
		ProjectID:     pid,
		FileName:      "a.go",
		FromLine:      1,
		ToLine:        5,
		Text:          "error swallowed",
		CreatedAt:     base,
	})
	if err != nil {
		t.Fatalf("add summary: %v", err)
	}
	if first.Severity != SeverityInfo || first.Kind != SummaryKindHunk {
		t.Fatalf("defaults = %q/%q, want %q/%q",
			first.Severity, first.Kind, SeverityInfo, SummaryKindHunk)
	}
	if first.ID == 0 || !first.CreatedAt.Equal(base) {
		t.Fatalf("id/created = %d/%v, want generated id and %v", first.ID, first.CreatedAt, base)
	}
	second, err := db.AddSummary(Summary{
		PipelineRunID: runRow,
		ProjectID:     pid,
		FileName:      "b.go",
		FromLine:      20,
		ToLine:        22,
		Severity:      SeverityMajor,
		Text:          "nil deref possible",
		Kind:          SummaryKindFile,
		CreatedAt:     base.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("add second summary: %v", err)
	}
	if second.ID != first.ID+1 {
		t.Fatalf("second id = %d, want %d (AUTOINCREMENT order)", second.ID, first.ID+1)
	}

	byRun, err := db.ListSummariesByRun(runRow)
	if err != nil {
		t.Fatalf("list by run: %v", err)
	}
	if len(byRun) != 2 || byRun[0].Text != "error swallowed" || byRun[1].Text != "nil deref possible" {
		t.Fatalf("by run = %+v, want generation order", byRun)
	}
	byProject, err := db.ListSummariesByProject(pid)
	if err != nil {
		t.Fatalf("list by project: %v", err)
	}
	if len(byProject) != 2 || byProject[0].Text != "nil deref possible" || byProject[1].Text != "error swallowed" {
		t.Fatalf("by project = %+v, want newest first", byProject)
	}

	// Unknown run has no summaries and no error.
	if n, err := db.ListSummariesByRun(runRow + 99); err != nil || len(n) != 0 {
		t.Fatalf("unknown run summaries = %+v err=%v, want none", n, err)
	}
}

func TestExplanationsAndRequests(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/expl", "main")
	sid := createSession(t, db, pid, bid, "sess-e")

	e1, err := db.AddExplanation(Explanation{
		ID:        "exp-1",
		SessionID: sid,
		FilePath:  "a.go",
		StartLine: 3,
		EndLine:   7,
		Body:      "retry loop caps at 3",
		CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("add explanation: %v", err)
	}
	if _, err := db.AddExplanation(Explanation{
		ID:        "exp-2",
		SessionID: sid,
		FilePath:  "b.go",
		StartLine: 1,
		EndLine:   2,
		Body:      "mutex guards map",
		CreatedAt: base.Add(10 * time.Second),
	}); err != nil {
		t.Fatalf("add second explanation: %v", err)
	}

	// Wire shape: the server's Explanation JSON carries no session field.
	wire, err := json.Marshal(e1)
	if err != nil {
		t.Fatalf("marshal explanation: %v", err)
	}
	if strings.Contains(string(wire), "sessionId") {
		t.Fatalf("explanation JSON leaks sessionId: %s", wire)
	}

	expls, err := db.ListExplanations(sid)
	if err != nil {
		t.Fatalf("list explanations: %v", err)
	}
	if len(expls) != 2 || expls[0].ID != "exp-1" || expls[1].ID != "exp-2" {
		t.Fatalf("explanations = %+v, want [exp-1 exp-2]", expls)
	}
	if expls[0].SessionID != sid {
		t.Fatalf("explanation SessionID = %q, want %q", expls[0].SessionID, sid)
	}

	r1, err := db.AddExplanationRequest(ExplanationRequest{
		ID:        "req-1",
		SessionID: sid,
		FilePath:  "a.go",
		StartLine: 3,
		EndLine:   7,
		CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("add explanation request: %v", err)
	}
	if _, err := db.AddExplanationRequest(ExplanationRequest{
		ID:        "req-2",
		SessionID: sid,
		FilePath:  "c.go",
		StartLine: 9,
		EndLine:   9,
		CreatedAt: base.Add(time.Second),
	}); err != nil {
		t.Fatalf("add second request: %v", err)
	}
	wire, err = json.Marshal(r1)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if strings.Contains(string(wire), "sessionId") {
		t.Fatalf("explanation request JSON leaks sessionId: %s", wire)
	}

	if err := db.ResolveExplanationRequest("req-1"); err != nil {
		t.Fatalf("resolve explanation request: %v", err)
	}
	reqs, err := db.ListExplanationRequests(sid)
	if err != nil {
		t.Fatalf("list requests: %v", err)
	}
	if len(reqs) != 2 || !reqs[0].Resolved || reqs[1].Resolved {
		t.Fatalf("requests = %+v, want req-1 resolved and req-2 open", reqs)
	}
	if err := db.ResolveExplanationRequest("req-9"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve unknown request = %v, want ErrNotFound", err)
	}
}

func TestReviewWireJSONMatchesServerShapes(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/wire", "main")
	sid := createSession(t, db, pid, bid, "sess-w")

	at := base.Add(5 * time.Second)
	addComment(t, db, "c-wire", sid, pid, "body", base)
	if err := db.ResolveComment("c-wire", at); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	c, err := db.GetComment("c-wire")
	if err != nil {
		t.Fatalf("get comment: %v", err)
	}
	wire, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal comment: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(wire, &m); err != nil {
		t.Fatalf("unmarshal comment wire: %v", err)
	}
	// Server Feedback wire keys, required verbatim.
	for _, key := range []string{"id", "sessionId", "filePath", "startLine", "endLine", "body", "createdAt", "resolved", "resolvedAt"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("comment JSON missing %q: %s", key, wire)
		}
	}
	if m["filePath"] != "a.go" || m["startLine"] != float64(1) || m["endLine"] != float64(2) {
		t.Fatalf("comment wire anchors = %v, want a.go 1..2", m)
	}
	if m["source"] != CommentSourceHuman {
		t.Fatalf("comment wire source = %v, want %q", m["source"], CommentSourceHuman)
	}
}

func TestEventsReplayAfterRestart(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/events", "main")
	sid := createSession(t, db, pid, bid, "sess-ev")

	types := []string{EventReview, EventExplanationRequest, EventExplanation}
	payloads := []string{
		`{"review":{"commentCount":2}}`,
		`{"explanationRequest":{"id":"req-1"}}`,
		`{"explanation":{"id":"exp-1","body":"why"}}`,
	}
	var seqs []int64
	for i := range types {
		seq, err := db.PublishEvent(types[i], pid, sid, json.RawMessage(payloads[i]))
		if err != nil {
			t.Fatalf("publish event %s: %v", types[i], err)
		}
		seqs = append(seqs, seq)
		if int64(i+1) != seq {
			t.Fatalf("seq = %d, want %d (global AUTOINCREMENT)", seq, i+1)
		}
	}

	// Simulated restart: a second handle onto the same shared-cache memory
	// database reads the persisted rows exactly as a reopened process
	// would.
	restarted, err := Open(":memory:")
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer restarted.Close()

	got, err := restarted.ListEvents(pid, 0)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("replayed events = %d rows, want 3", len(got))
	}
	for i, e := range got {
		if e.Seq != seqs[i] || e.Type != types[i] || string(e.Payload) != payloads[i] {
			t.Fatalf("event[%d] = seq %d type %q payload %s, want seq %d type %q payload %s",
				i, e.Seq, e.Type, e.Payload, seqs[i], types[i], payloads[i])
		}
		if e.ProjectID != pid || e.SessionID != sid {
			t.Fatalf("event[%d] anchors = %s/%s, want %s/%s", i, e.ProjectID, e.SessionID, pid, sid)
		}
	}

	// afterSeq replay semantics: only strictly newer rows.
	after, err := restarted.ListEvents(pid, seqs[0])
	if err != nil {
		t.Fatalf("list events after %d: %v", seqs[0], err)
	}
	if len(after) != 2 || after[0].Seq != seqs[1] || after[1].Seq != seqs[2] {
		t.Fatalf("events after %d = %+v, want the two newer rows", seqs[0], after)
	}
	if n, err := restarted.ListEvents(pid, seqs[2]); err != nil || len(n) != 0 {
		t.Fatalf("events after last = %+v err=%v, want none", n, err)
	}

	// Per-session replay sees the same rows.
	bySession, err := restarted.ListEventsBySession(sid, seqs[1])
	if err != nil {
		t.Fatalf("list events by session: %v", err)
	}
	if len(bySession) != 1 || bySession[0].Seq != seqs[2] {
		t.Fatalf("by session after %d = %+v, want only the last event", seqs[1], bySession)
	}

	// Empty payload defaults to the empty object; junk is rejected.
	seq, err := db.PublishEvent(EventReview, pid, sid, nil)
	if err != nil {
		t.Fatalf("publish empty payload: %v", err)
	}
	if _, err := db.PublishEvent(EventReview, pid, sid, json.RawMessage("{oops")); err == nil {
		t.Fatal("publish invalid payload succeeded, want error")
	}
	if _, err := db.PublishEvent("", pid, sid, nil); err == nil {
		t.Fatal("publish without type succeeded, want error")
	}
	last, err := db.ListEvents(pid, seq-1)
	if err != nil {
		t.Fatalf("get last event: %v", err)
	}
	if len(last) != 1 || string(last[0].Payload) != "{}" {
		t.Fatalf("empty payload stored as %+v, want one event with {}", last)
	}
}

func TestSubmitReviewAtomicAndPartialFailure(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/submit", "main")
	sid := createSession(t, db, pid, bid, "sess-sub")

	sub := ReviewSubmission{
		SessionID: sid,
		ProjectID: pid,
		EventType: EventReview,
		Payload:   json.RawMessage(`{"commentCount":2,"summary":"two fixes"}`),
		Comments: []Comment{
			{ID: "ac-1", FilePath: "a.go", StartLine: 1, EndLine: 4, Body: "check the error"},
			{ID: "ac-2", FilePath: "b.go", StartLine: 10, EndLine: 12, Body: "guard the nil map"},
		},
	}
	seq, err := db.SubmitReview(sub)
	if err != nil {
		t.Fatalf("submit review: %v", err)
	}

	for _, id := range []string{"ac-1", "ac-2"} {
		c, err := db.GetComment(id)
		if err != nil {
			t.Fatalf("get submitted comment %s: %v", id, err)
		}
		if c.SessionID != sid || c.ProjectID != pid || c.Source != CommentSourceAgent {
			t.Fatalf("submitted comment %s = %s/%s/%s, want %s/%s/%s",
				id, c.SessionID, c.ProjectID, c.Source, sid, pid, CommentSourceAgent)
		}
		if c.Resolved {
			t.Fatalf("submitted comment %s pre-resolved", id)
		}
	}
	events, err := db.ListEvents(pid, 0)
	if err != nil {
		t.Fatalf("list events after submit: %v", err)
	}
	if len(events) != 1 || events[0].Seq != seq || events[0].Type != EventReview {
		t.Fatalf("submit events = %+v (seq %d), want exactly one review event %d", events, seq, seq)
	}
	if string(events[0].Payload) != `{"commentCount":2,"summary":"two fixes"}` {
		t.Fatalf("event payload = %s, want submitted payload", events[0].Payload)
	}

	// Partial failure: a duplicate comment id violates the primary key
	// after the first insert succeeded; the transaction must roll both the
	// successful comment AND the event back.
	bad := sub
	bad.Comments = []Comment{
		{ID: "dup", FilePath: "a.go", StartLine: 1, EndLine: 2, Body: "first"},
		{ID: "dup", FilePath: "a.go", StartLine: 3, EndLine: 4, Body: "second"},
	}
	if _, err := db.SubmitReview(bad); err == nil {
		t.Fatal("submit with duplicate comment id succeeded, want failure")
	}
	if n := mustCount(t, db, `SELECT COUNT(*) FROM comments`); n != 2 {
		t.Fatalf("comments after failed submit = %d, want 2 (nothing rolled in)", n)
	}
	if n := mustCount(t, db, `SELECT COUNT(*) FROM events`); n != 1 {
		t.Fatalf("events after failed submit = %d, want 1 (event rolled back)", n)
	}
	if _, err := db.GetComment("dup"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetComment(dup) = %v, want ErrNotFound", err)
	}

	// Validation happens before anything is written.
	if _, err := db.SubmitReview(ReviewSubmission{EventType: "", Comments: sub.Comments}); err == nil {
		t.Fatal("submit without event type succeeded, want error")
	}
	if _, err := db.SubmitReview(ReviewSubmission{EventType: EventReview, Payload: json.RawMessage("nope")}); err == nil {
		t.Fatal("submit with invalid payload succeeded, want error")
	}
	if n := mustCount(t, db, `SELECT COUNT(*) FROM comments`); n != 2 {
		t.Fatalf("comments after invalid submits = %d, want 2", n)
	}
}

// TestResolvedSurvivesReopen is the milestone's durability proof: the only
// test with a file-backed store. Resolve, close, reopen the same database
// file, and the resolved state (and resolved_at) must still be there.
func TestResolvedSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reopen.db")
	db, err := Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	pid, bid := seedProjectBranch(t, db, "/repos/durable", "main")
	sid := createSession(t, db, pid, bid, "sess-d")
	addComment(t, db, "c-keep", sid, pid, "fix this", base)
	if err := db.ResolveComment("c-keep", base.Add(time.Second)); err != nil {
		t.Fatalf("resolve before reopen: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen %s: %v", path, err)
	}
	defer reopened.Close()

	c, err := reopened.GetComment("c-keep")
	if err != nil {
		t.Fatalf("get comment after reopen: %v", err)
	}
	if !c.Resolved {
		t.Fatal("resolved flag lost across reopen")
	}
	if c.ResolvedAt == nil || !c.ResolvedAt.Equal(base.Add(time.Second)) {
		t.Fatalf("ResolvedAt after reopen = %v, want %v", c.ResolvedAt, base.Add(time.Second))
	}
}

func TestBranchDeletionSurvival(t *testing.T) {
	db := openAt(t, ":memory:", nil)
	pid, bid := seedProjectBranch(t, db, "/repos/branch-delete", "feature")
	runRow := seedRun(t, db, pid, bid, "dddd0001", base)
	sid := createSession(t, db, pid, bid, "sess-b")
	if _, err := db.AddComment(Comment{
		ID:            "c-survivor",
		SessionID:     sid,
		ProjectID:     pid,
		BranchID:      bid,
		BranchName:    "feature",
		PipelineRunID: runRow,
		FilePath:      "a.go",
		StartLine:     1,
		EndLine:       3,
		Body:          "history keeper",
		Source:        CommentSourceAgent,
		CreatedAt:     base,
	}); err != nil {
		t.Fatalf("seed comment: %v", err)
	}
	if _, err := db.AddSummary(Summary{
		PipelineRunID: runRow,
		ProjectID:     pid,
		FileName:      "a.go",
		FromLine:      1,
		ToLine:        3,
		Text:          "run summary",
	}); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	if _, err := db.PublishEvent(EventReview, pid, sid, nil); err != nil {
		t.Fatalf("seed event: %v", err)
	}

	// Branch cleanup (a future DeleteBranch goes through the same SQL).
	if _, err := db.Exec(`DELETE FROM branches WHERE id = ?`, bid); err != nil {
		t.Fatalf("delete branch: %v", err)
	}

	// The comment survives, detached from session/branch/run, with its
	// branch_name snapshot and project anchor intact.
	survivor, err := db.GetComment("c-survivor")
	if err != nil {
		t.Fatalf("get comment after branch delete: %v", err)
	}
	if survivor.SessionID != "" || survivor.BranchID != 0 || survivor.PipelineRunID != 0 {
		t.Fatalf("survivor links = session %q branch %d run %d, want all detached",
			survivor.SessionID, survivor.BranchID, survivor.PipelineRunID)
	}
	if survivor.BranchName != "feature" || survivor.ProjectID != pid || survivor.Body != "history keeper" {
		t.Fatalf("survivor snapshot = %q/%q/%q, want feature/%s/history keeper",
			survivor.BranchName, survivor.ProjectID, survivor.Body, pid)
	}
	byProject, err := db.ListCommentsByProject(pid)
	if err != nil || len(byProject) != 1 || byProject[0].ID != "c-survivor" {
		t.Fatalf("project history = %+v err=%v, want the survivor", byProject, err)
	}

	// Everything else cascades away with the branch.
	for _, check := range []struct{ table string }{
		{"branches"}, {"pipeline_runs"}, {"summaries"}, {"sessions"}, {"events"},
	} {
		if n := mustCount(t, db, `SELECT COUNT(*) FROM `+check.table); n != 0 {
			t.Fatalf("%s rows after branch delete = %d, want 0", check.table, n)
		}
	}
}

func TestReviewNotFoundSentinels(t *testing.T) {
	// Empty store: every lookup-style call must surface ErrNotFound.
	cases := []struct {
		name string
		call func(db *DB) error
	}{
		{"get session", func(db *DB) error { _, err := db.GetSession("none"); return err }},
		{"delete session", func(db *DB) error { return db.DeleteSession("none") }},
		{"update session diff", func(db *DB) error { return db.UpdateSessionDiff("none", "d", "b", "h") }},
		{"get comment", func(db *DB) error { _, err := db.GetComment("none"); return err }},
		{"resolve comment", func(db *DB) error { return db.ResolveComment("none", base) }},
		{"delete comment", func(db *DB) error { return db.DeleteComment("none") }},
		{"resolve explanation request", func(db *DB) error { return db.ResolveExplanationRequest("none") }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			db := openAt(t, ":memory:", nil)
			if err := tt.call(db); !errors.Is(err, ErrNotFound) {
				t.Fatalf("%s = %v, want ErrNotFound", tt.name, err)
			}
		})
	}
}

func TestReviewCheckConstraints(t *testing.T) {
	cases := []struct {
		name string
		exec func(db *DB) error
	}{
		{"bad severity", func(db *DB) error {
			pid, bid := seedProjectBranch(t, db, "/repos/check-sev", "main")
			runRow := seedRun(t, db, pid, bid, "eeee0001", base)
			_, err := db.AddSummary(Summary{
				PipelineRunID: runRow, ProjectID: pid, FileName: "a.go",
				FromLine: 1, ToLine: 2, Text: "x", Severity: "blocker",
			})
			return err
		}},
		{"bad kind", func(db *DB) error {
			pid, bid := seedProjectBranch(t, db, "/repos/check-kind", "main")
			runRow := seedRun(t, db, pid, bid, "eeee0002", base)
			_, err := db.AddSummary(Summary{
				PipelineRunID: runRow, ProjectID: pid, FileName: "a.go",
				FromLine: 1, ToLine: 2, Text: "x", Kind: "line",
			})
			return err
		}},
		{"bad source", func(db *DB) error {
			pid, bid := seedProjectBranch(t, db, "/repos/check-src", "main")
			sid := createSession(t, db, pid, bid, "sess-check")
			_, err := db.AddComment(Comment{
				ID: "c-bad", SessionID: sid, ProjectID: pid, FilePath: "a.go",
				StartLine: 1, EndLine: 2, Body: "x", Source: "robot",
			})
			return err
		}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			db := openAt(t, ":memory:", nil)
			err := tt.exec(db)
			if err == nil {
				t.Fatalf("%s: CHECK constraint not enforced", tt.name)
			}
			if errors.Is(err, ErrNotFound) {
				t.Fatalf("%s: failed with wrong error: %v", tt.name, err)
			}
		})
	}
}
