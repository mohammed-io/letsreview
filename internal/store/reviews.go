package store

// Schema §2 (reviews): sessions, summaries, comments, explanations,
// explanation requests, and the global review event log. The types below
// mirror the server's in-memory review model; JSON tags match the server's
// existing wire shapes field-for-field where one exists (Comment ↔
// server.Feedback, Explanation, ExplanationRequest, ReviewEvent), so the
// server adapter can marshal store rows directly.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Session modes (schema §2, sessions.mode). The column has no CHECK bound;
// these are the values the server adapter uses.
const (
	SessionModeWorking = "working"
	SessionModeStaged  = "staged"
	SessionModeRefs    = "refs"
)

// Summary severities (schema §2 CHECK).
const (
	SeverityInfo     = "info"
	SeverityTrivial  = "trivial"
	SeverityMinor    = "minor"
	SeverityMajor    = "major"
	SeverityCritical = "critical"
)

// Summary kinds (schema §2 CHECK).
const (
	SummaryKindFile     = "file"
	SummaryKindHunk     = "hunk"
	SummaryKindOverview = "overview"
)

// Comment sources (schema §2 CHECK).
const (
	CommentSourceHuman = "human"
	CommentSourceAgent = "agent"
)

// Review event types stored in events.type; each names the shape carried in
// events.payload.
const (
	EventReview             = "review"
	EventExplanationRequest = "explanation_request"
	EventExplanation        = "explanation"
)

// Session mirrors schema §2 sessions: one review session anchored to a
// project branch, holding the raw unified diff it was created against plus
// the AI summary. Stats/Meta round-trip as the JSON objects stored in the
// stats/meta columns.
type Session struct {
	ID        string            `json:"id"`
	ProjectID string            `json:"projectID"`
	BranchID  int64             `json:"branchID"`
	Title     string            `json:"title"`
	Mode      string            `json:"mode"`
	BaseRef   string            `json:"baseRef"`
	HeadRef   string            `json:"headRef"`
	Diff      string            `json:"diff"`
	Summary   string            `json:"summary"`
	Stats     map[string]int    `json:"stats"`
	Meta      map[string]string `json:"meta"`
	CreatedAt time.Time         `json:"createdAt"`
}

// Summary mirrors schema §2 summaries: one AI observation anchored to a
// pipeline run and a file range. Severity and Kind are CHECK-bound values
// from the Severity*/SummaryKind* constants.
type Summary struct {
	ID            int64     `json:"id"`
	PipelineRunID int64     `json:"pipelineRunID"`
	ProjectID     string    `json:"projectID"`
	FileName      string    `json:"fileName"`
	FromLine      int       `json:"fromLine"`
	ToLine        int       `json:"toLine"`
	Severity      string    `json:"severity"`
	Text          string    `json:"text"`
	Kind          string    `json:"kind"`
	CreatedAt     time.Time `json:"createdAt"`
}

// Comment mirrors schema §2 comments and the server's Feedback wire shape
// ({id,sessionId,filePath,startLine,endLine,body,createdAt,resolved,
// resolvedAt}); the columns file_name/from_line/to_line map those wire
// fields. Anchoring context beyond the session (branch id, run id) is
// optional: 0 stores NULL, and BranchName is the plain-text snapshot that
// keeps history displayable after the branch (and its sessions) is deleted.
type Comment struct {
	ID            string     `json:"id"`
	SessionID     string     `json:"sessionId"`
	BranchID      int64      `json:"branchId,omitempty"`
	BranchName    string     `json:"branchName,omitempty"`
	PipelineRunID int64      `json:"pipelineRunId,omitempty"`
	ProjectID     string     `json:"projectId,omitempty"`
	FilePath      string     `json:"filePath"`
	StartLine     int        `json:"startLine"`
	EndLine       int        `json:"endLine"`
	Body          string     `json:"body"`
	Source        string     `json:"source"`
	CreatedAt     time.Time  `json:"createdAt"`
	Resolved      bool       `json:"resolved"`
	ResolvedAt    *time.Time `json:"resolvedAt,omitempty"`
}

// Explanation mirrors schema §2 explanations and the server's Explanation
// wire shape. SessionID is the row's owner link, kept out of the JSON
// because the wire shape carries no session field.
type Explanation struct {
	ID        string    `json:"id"`
	SessionID string    `json:"-"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
}

// ExplanationRequest mirrors schema §2 explanation_requests and the server's
// ExplanationRequest wire shape (id/filePath/startLine/endLine/createdAt/
// resolved).
type ExplanationRequest struct {
	ID        string    `json:"id"`
	SessionID string    `json:"-"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	CreatedAt time.Time `json:"createdAt"`
	Resolved  bool      `json:"resolved"`
}

// ReviewEvent mirrors schema §2 events: one entry of the project-global
// review log. Payload is the raw JSON of a review, explanation_request, or
// explanation event; the server adapter decodes it into the wire pointers
// its ReviewEvent shape carries. Seq is global (AUTOINCREMENT) and replaces
// the in-memory server's per-store nextEventSeq.
type ReviewEvent struct {
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	ProjectID string          `json:"projectID"`
	SessionID string          `json:"sessionId"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"createdAt"`
}

// ReviewSubmission is one atomic agent review: the comment rows and the
// single review event announcing them are written in one transaction, so a
// failure partway through the batch leaves neither.
type ReviewSubmission struct {
	// SessionID and ProjectID anchor both the event and every comment;
	// they are copied onto each comment.
	SessionID string
	ProjectID string
	// EventType and Payload describe the single events row.
	EventType string
	Payload   json.RawMessage
	// Comments carry per-comment identity (ID) and anchor
	// (FilePath/StartLine/EndLine/Body); SessionID, ProjectID and Source
	// are forced to the submission's values and CommentSourceAgent.
	Comments []Comment
}

// execer is satisfied by both *sql.DB and *sql.Tx, so the comment/event
// insert helpers serve standalone statements and transactions alike.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// stampTS normalizes a timestamp for storage: UTC, whole seconds. A zero
// time becomes the current time.
func stampTS(ts time.Time) time.Time {
	if ts.IsZero() {
		ts = time.Now()
	}
	return ts.UTC().Truncate(time.Second)
}

// nullableText maps an empty optional reference to SQL NULL.
func nullableText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ---------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------

const sessionColumns = `id, project_id, branch_id, title, mode, base_ref,` +
	` head_ref, diff, summary, stats, meta, created_at`

// CreateSession inserts s and returns it with store-side defaults applied
// (mode working, empty stats/meta objects, created_at now). The caller
// supplies the id; an empty one is an error. Unknown projects or branches
// violate foreign keys and error.
func (d *DB) CreateSession(s Session) (Session, error) {
	if s.ID == "" {
		return Session{}, errors.New("store: create session: id required")
	}
	if s.Mode == "" {
		s.Mode = SessionModeWorking
	}
	if s.Stats == nil {
		s.Stats = map[string]int{}
	}
	if s.Meta == nil {
		s.Meta = map[string]string{}
	}
	s.CreatedAt = stampTS(s.CreatedAt)
	stats, err := json.Marshal(s.Stats)
	if err != nil {
		return Session{}, fmt.Errorf("store: create session %s: stats: %w", s.ID, err)
	}
	meta, err := json.Marshal(s.Meta)
	if err != nil {
		return Session{}, fmt.Errorf("store: create session %s: meta: %w", s.ID, err)
	}
	if _, err := d.Exec(`
		INSERT INTO sessions (`+sessionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, s.ID, s.ProjectID, s.BranchID, s.Title, s.Mode, s.BaseRef,
		s.HeadRef, s.Diff, s.Summary, string(stats), string(meta), s.CreatedAt.Unix(),
	); err != nil {
		return Session{}, fmt.Errorf("store: create session %s: %w", s.ID, err)
	}
	return s, nil
}

// GetSession returns the session with id, or ErrNotFound.
func (d *DB) GetSession(id string) (Session, error) {
	s, err := scanSession(d.QueryRow(`
		SELECT `+sessionColumns+`
		FROM sessions WHERE id = ?
	`, id).Scan)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Session{}, fmt.Errorf("store: session %s: %w", id, ErrNotFound)
	case err != nil:
		return Session{}, fmt.Errorf("store: get session %s: %w", id, err)
	}
	return s, nil
}

// ListSessions returns the project's sessions newest-first (created_at
// DESC, insertion order as the same-second tiebreak).
func (d *DB) ListSessions(projectID string) ([]Session, error) {
	rows, err := d.Query(`
		SELECT `+sessionColumns+`
		FROM sessions
		WHERE project_id = ?
		ORDER BY created_at DESC, rowid DESC
	`, projectID)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions of %s: %w", projectID, err)
	}
	defer rows.Close()

	var out []Session
	for rows.Next() {
		s, err := scanSession(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("store: list sessions of %s: %w", projectID, err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// UpdateSessionDiff replaces a session's diff identity: the raw unified
// diff text plus the base/head refs it was captured against. (Sessions
// carry no separate hash column; pipeline_runs.diff_hash is the harness
// side's identity for the same content.) Unknown sessions are ErrNotFound.
func (d *DB) UpdateSessionDiff(id, diff, baseRef, headRef string) error {
	return updateOne(d, "update session diff",
		`UPDATE sessions SET diff = ?, base_ref = ?, head_ref = ? WHERE id = ?`,
		diff, baseRef, headRef, id)
}

// DeleteSession removes the session row. Explanations, explanation
// requests, and events cascade; comments survive detached (session_id set
// NULL). Unknown sessions are ErrNotFound.
func (d *DB) DeleteSession(id string) error {
	return deleteOne(d, "delete session", `DELETE FROM sessions WHERE id = ?`, id)
}

func scanSession(scan func(...any) error) (Session, error) {
	var s Session
	var created int64
	var stats, meta string
	err := scan(&s.ID, &s.ProjectID, &s.BranchID, &s.Title, &s.Mode, &s.BaseRef,
		&s.HeadRef, &s.Diff, &s.Summary, &stats, &meta, &created)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Session{}, err // caller wraps as ErrNotFound
	case err != nil:
		return Session{}, fmt.Errorf("store: scan session: %w", err)
	}
	if err := json.Unmarshal([]byte(stats), &s.Stats); err != nil {
		return Session{}, fmt.Errorf("store: scan session stats: %w", err)
	}
	if err := json.Unmarshal([]byte(meta), &s.Meta); err != nil {
		return Session{}, fmt.Errorf("store: scan session meta: %w", err)
	}
	s.CreatedAt = time.Unix(created, 0).UTC()
	return s, nil
}

// ---------------------------------------------------------------------------
// Comments
// ---------------------------------------------------------------------------

const commentColumns = `id, session_id, branch_id, branch_name, pipeline_run_id,` +
	` project_id, file_name, from_line, to_line, body, source, created_at,` +
	` resolved, resolved_at`

// AddComment inserts one comment row and returns it with store-side defaults
// applied (source human, created_at now). The caller supplies the id and any
// anchoring context; a zero BranchID/PipelineRunID or empty SessionID stores
// NULL for that link. Unknown sessions, branches, runs, or projects violate
// foreign keys and error.
func (d *DB) AddComment(c Comment) (Comment, error) {
	stored, err := insertComment(d, c)
	if err != nil {
		return Comment{}, fmt.Errorf("store: add comment: %w", err)
	}
	return stored, nil
}

func insertComment(e execer, c Comment) (Comment, error) {
	if c.ID == "" {
		return Comment{}, errors.New("comment id required")
	}
	if c.Source == "" {
		c.Source = CommentSourceHuman
	}
	c.CreatedAt = stampTS(c.CreatedAt)
	var branchID, runID, resolvedAt any
	if c.BranchID != 0 {
		branchID = c.BranchID
	}
	if c.PipelineRunID != 0 {
		runID = c.PipelineRunID
	}
	if c.ResolvedAt != nil {
		resolvedAt = c.ResolvedAt.UTC().Truncate(time.Second).Unix()
	}
	if _, err := e.Exec(`
		INSERT INTO comments (`+commentColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, c.ID, nullableText(c.SessionID), branchID, c.BranchName, runID, c.ProjectID,
		c.FilePath, c.StartLine, c.EndLine, c.Body, c.Source, c.CreatedAt.Unix(),
		c.Resolved, resolvedAt,
	); err != nil {
		return Comment{}, err
	}
	return c, nil
}

// GetComment returns the comment with id, or ErrNotFound.
func (d *DB) GetComment(id string) (Comment, error) {
	c, err := scanComment(d.QueryRow(`
		SELECT `+commentColumns+`
		FROM comments WHERE id = ?
	`, id).Scan)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Comment{}, fmt.Errorf("store: comment %s: %w", id, ErrNotFound)
	case err != nil:
		return Comment{}, fmt.Errorf("store: get comment %s: %w", id, err)
	}
	return c, nil
}

// ListComments returns the session's comments chronologically (created_at
// ASC, insertion order as the same-second tiebreak).
func (d *DB) ListComments(sessionID string) ([]Comment, error) {
	return d.listComments(`
		SELECT `+commentColumns+`
		FROM comments
		WHERE session_id = ?
		ORDER BY created_at, rowid
	`, sessionID)
}

// ListUnresolvedComments returns the session's comments with resolved = 0,
// in ListComments order.
func (d *DB) ListUnresolvedComments(sessionID string) ([]Comment, error) {
	return d.listComments(`
		SELECT `+commentColumns+`
		FROM comments
		WHERE session_id = ? AND resolved = 0
		ORDER BY created_at, rowid
	`, sessionID)
}

// ListCommentsByProject returns every comment ever made on the project —
// including rows detached from deleted sessions/branches — newest-first
// (created_at DESC, insertion order as the same-second tiebreak).
func (d *DB) ListCommentsByProject(projectID string) ([]Comment, error) {
	return d.listComments(`
		SELECT `+commentColumns+`
		FROM comments
		WHERE project_id = ?
		ORDER BY created_at DESC, rowid DESC
	`, projectID)
}

func (d *DB) listComments(query string, args ...any) ([]Comment, error) {
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Comment
	for rows.Next() {
		c, err := scanComment(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ResolveComment marks the comment resolved and stamps resolved_at with ts
// (zero = now). Unknown comments are ErrNotFound.
func (d *DB) ResolveComment(id string, ts time.Time) error {
	return updateOne(d, "resolve comment",
		`UPDATE comments SET resolved = 1, resolved_at = ? WHERE id = ?`,
		stampTS(ts).Unix(), id)
}

// DeleteComment removes the comment row. Unknown comments are ErrNotFound.
func (d *DB) DeleteComment(id string) error {
	return deleteOne(d, "delete comment", `DELETE FROM comments WHERE id = ?`, id)
}

func scanComment(scan func(...any) error) (Comment, error) {
	var c Comment
	var created int64
	var resolved int64
	var sessionID sql.NullString
	var branchID, runID, resolvedAt sql.NullInt64
	err := scan(&c.ID, &sessionID, &branchID, &c.BranchName, &runID, &c.ProjectID,
		&c.FilePath, &c.StartLine, &c.EndLine, &c.Body, &c.Source, &created,
		&resolved, &resolvedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Comment{}, err // caller wraps as ErrNotFound
	case err != nil:
		return Comment{}, fmt.Errorf("store: scan comment: %w", err)
	}
	c.SessionID = sessionID.String
	c.BranchID = branchID.Int64
	c.PipelineRunID = runID.Int64
	c.CreatedAt = time.Unix(created, 0).UTC()
	c.Resolved = resolved != 0
	if resolvedAt.Valid {
		t := time.Unix(resolvedAt.Int64, 0).UTC()
		c.ResolvedAt = &t
	}
	return c, nil
}

// ---------------------------------------------------------------------------
// Summaries
// ---------------------------------------------------------------------------

// AddSummary inserts one summary row and returns it with the generated id
// and store-side defaults applied (severity info, kind hunk, created_at
// now). Unknown runs or projects violate foreign keys and error; explicit
// severity/kind values outside the schema CHECK lists are rejected by
// SQLite.
func (d *DB) AddSummary(s Summary) (Summary, error) {
	if s.Severity == "" {
		s.Severity = SeverityInfo
	}
	if s.Kind == "" {
		s.Kind = SummaryKindHunk
	}
	s.CreatedAt = stampTS(s.CreatedAt)
	res, err := d.Exec(`
		INSERT INTO summaries
			(pipeline_run_id, project_id, file_name, from_line, to_line,
			 severity, text, kind, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, s.PipelineRunID, s.ProjectID, s.FileName, s.FromLine, s.ToLine,
		s.Severity, s.Text, s.Kind, s.CreatedAt.Unix(),
	)
	if err != nil {
		return Summary{}, fmt.Errorf("store: add summary: %w", err)
	}
	s.ID, err = res.LastInsertId()
	if err != nil {
		return Summary{}, fmt.Errorf("store: add summary: row id: %w", err)
	}
	return s, nil
}

// ListSummariesByRun returns the run's summaries in generation order (row
// id ASC).
func (d *DB) ListSummariesByRun(pipelineRunID int64) ([]Summary, error) {
	return d.listSummaries(`
		SELECT id, pipeline_run_id, project_id, file_name, from_line, to_line,
		       severity, text, kind, created_at
		FROM summaries
		WHERE pipeline_run_id = ?
		ORDER BY id
	`, pipelineRunID)
}

// ListSummariesByProject returns every summary anchored to the project's
// runs, newest-first (created_at DESC, row id DESC as tiebreak).
func (d *DB) ListSummariesByProject(projectID string) ([]Summary, error) {
	return d.listSummaries(`
		SELECT id, pipeline_run_id, project_id, file_name, from_line, to_line,
		       severity, text, kind, created_at
		FROM summaries
		WHERE project_id = ?
		ORDER BY created_at DESC, id DESC
	`, projectID)
}

func (d *DB) listSummaries(query string, arg any) ([]Summary, error) {
	rows, err := d.Query(query, arg)
	if err != nil {
		return nil, fmt.Errorf("store: list summaries: %w", err)
	}
	defer rows.Close()

	var out []Summary
	for rows.Next() {
		var s Summary
		var created int64
		if err := rows.Scan(&s.ID, &s.PipelineRunID, &s.ProjectID, &s.FileName,
			&s.FromLine, &s.ToLine, &s.Severity, &s.Text, &s.Kind, &created,
		); err != nil {
			return nil, fmt.Errorf("store: scan summary: %w", err)
		}
		s.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Explanations
// ---------------------------------------------------------------------------

// AddExplanation inserts one explanation and returns it with created_at
// applied. The caller supplies the id; an empty one is an error. Unknown
// sessions violate the foreign key and error.
func (d *DB) AddExplanation(e Explanation) (Explanation, error) {
	if e.ID == "" {
		return Explanation{}, errors.New("store: add explanation: id required")
	}
	e.CreatedAt = stampTS(e.CreatedAt)
	if _, err := d.Exec(`
		INSERT INTO explanations (id, session_id, file_name, from_line, to_line, body, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, e.ID, e.SessionID, e.FilePath, e.StartLine, e.EndLine, e.Body, e.CreatedAt.Unix(),
	); err != nil {
		return Explanation{}, fmt.Errorf("store: add explanation %s: %w", e.ID, err)
	}
	return e, nil
}

// ListExplanations returns the session's explanations chronologically
// (created_at ASC, insertion order as the same-second tiebreak).
func (d *DB) ListExplanations(sessionID string) ([]Explanation, error) {
	rows, err := d.Query(`
		SELECT id, session_id, file_name, from_line, to_line, body, created_at
		FROM explanations
		WHERE session_id = ?
		ORDER BY created_at, rowid
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("store: list explanations of %s: %w", sessionID, err)
	}
	defer rows.Close()

	var out []Explanation
	for rows.Next() {
		var e Explanation
		var created int64
		if err := rows.Scan(&e.ID, &e.SessionID, &e.FilePath, &e.StartLine,
			&e.EndLine, &e.Body, &created,
		); err != nil {
			return nil, fmt.Errorf("store: scan explanation: %w", err)
		}
		e.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Explanation requests
// ---------------------------------------------------------------------------

// AddExplanationRequest inserts one explanation request and returns it with
// created_at applied. The caller supplies the id; an empty one is an error.
// Unknown sessions violate the foreign key and error.
func (d *DB) AddExplanationRequest(r ExplanationRequest) (ExplanationRequest, error) {
	if r.ID == "" {
		return ExplanationRequest{}, errors.New("store: add explanation request: id required")
	}
	r.CreatedAt = stampTS(r.CreatedAt)
	if _, err := d.Exec(`
		INSERT INTO explanation_requests
			(id, session_id, file_name, from_line, to_line, resolved, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, r.ID, r.SessionID, r.FilePath, r.StartLine, r.EndLine, r.Resolved, r.CreatedAt.Unix(),
	); err != nil {
		return ExplanationRequest{}, fmt.Errorf("store: add explanation request %s: %w", r.ID, err)
	}
	return r, nil
}

// ListExplanationRequests returns the session's explanation requests
// chronologically (created_at ASC, insertion order as the same-second
// tiebreak).
func (d *DB) ListExplanationRequests(sessionID string) ([]ExplanationRequest, error) {
	rows, err := d.Query(`
		SELECT id, session_id, file_name, from_line, to_line, resolved, created_at
		FROM explanation_requests
		WHERE session_id = ?
		ORDER BY created_at, rowid
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("store: list explanation requests of %s: %w", sessionID, err)
	}
	defer rows.Close()

	var out []ExplanationRequest
	for rows.Next() {
		var r ExplanationRequest
		var created, resolved int64
		if err := rows.Scan(&r.ID, &r.SessionID, &r.FilePath, &r.StartLine,
			&r.EndLine, &resolved, &created,
		); err != nil {
			return nil, fmt.Errorf("store: scan explanation request: %w", err)
		}
		r.CreatedAt = time.Unix(created, 0).UTC()
		r.Resolved = resolved != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// ResolveExplanationRequest marks the request resolved. The schema has no
// resolved_at column for requests, so only the flag flips. Unknown
// requests are ErrNotFound.
func (d *DB) ResolveExplanationRequest(id string) error {
	return updateOne(d, "resolve explanation request",
		`UPDATE explanation_requests SET resolved = 1 WHERE id = ?`, id)
}

// ---------------------------------------------------------------------------
// Events
// ---------------------------------------------------------------------------

// PublishEvent appends one review event and returns its global sequence
// number. Payload must be valid JSON; an empty payload stores the empty
// object. Unknown projects or sessions violate foreign keys and error.
func (d *DB) PublishEvent(eventType, projectID, sessionID string, payload json.RawMessage) (int64, error) {
	if eventType == "" {
		return 0, errors.New("store: publish event: type required")
	}
	payload, err := normalizePayload(payload)
	if err != nil {
		return 0, fmt.Errorf("store: publish event: %w", err)
	}
	seq, _, err := insertEvent(d, eventType, projectID, sessionID, payload, time.Time{})
	if err != nil {
		return 0, fmt.Errorf("store: publish event %s: %w", eventType, err)
	}
	return seq, nil
}

// ListEvents returns the project's events with seq > afterSeq in sequence
// order. afterSeq 0 returns the whole log. This is the restart-safe replay
// read: the same call after reopen yields the identical rows.
func (d *DB) ListEvents(projectID string, afterSeq int64) ([]ReviewEvent, error) {
	return d.listEvents(`
		SELECT seq, type, project_id, session_id, payload, created_at
		FROM events
		WHERE project_id = ? AND seq > ?
		ORDER BY seq
	`, projectID, afterSeq)
}

// ListEventsBySession returns one session's events with seq > afterSeq in
// sequence order.
func (d *DB) ListEventsBySession(sessionID string, afterSeq int64) ([]ReviewEvent, error) {
	return d.listEvents(`
		SELECT seq, type, project_id, session_id, payload, created_at
		FROM events
		WHERE session_id = ? AND seq > ?
		ORDER BY seq
	`, sessionID, afterSeq)
}

func (d *DB) listEvents(query string, args ...any) ([]ReviewEvent, error) {
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list events: %w", err)
	}
	defer rows.Close()

	var out []ReviewEvent
	for rows.Next() {
		var e ReviewEvent
		var payload string
		var created int64
		if err := rows.Scan(&e.Seq, &e.Type, &e.ProjectID, &e.SessionID,
			&payload, &created,
		); err != nil {
			return nil, fmt.Errorf("store: scan event: %w", err)
		}
		e.Payload = json.RawMessage(payload)
		e.CreatedAt = time.Unix(created, 0).UTC()
		out = append(out, e)
	}
	return out, rows.Err()
}

func insertEvent(e execer, eventType, projectID, sessionID string, payload json.RawMessage, ts time.Time) (int64, time.Time, error) {
	ts = stampTS(ts)
	res, err := e.Exec(`
		INSERT INTO events (type, project_id, session_id, payload, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, eventType, projectID, sessionID, string(payload), ts.Unix())
	if err != nil {
		return 0, time.Time{}, err
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("row id: %w", err)
	}
	return seq, ts, nil
}

// normalizePayload applies the payload column's JSON contract: empty
// becomes the empty object, anything else must already be valid JSON.
func normalizePayload(payload json.RawMessage) (json.RawMessage, error) {
	if len(payload) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(payload) {
		return nil, errors.New("payload: not valid JSON")
	}
	return payload, nil
}

// ---------------------------------------------------------------------------
// Atomic review submission
// ---------------------------------------------------------------------------

// SubmitReview inserts the submission's comments plus its single review
// event in one transaction and returns the event's sequence number. Any
// failure — including one partway through the comment batch, such as a
// duplicate comment id — rolls back everything: zero comments and zero
// events are written.
func (d *DB) SubmitReview(sub ReviewSubmission) (int64, error) {
	if sub.EventType == "" {
		return 0, errors.New("store: submit review: event type required")
	}
	payload, err := normalizePayload(sub.Payload)
	if err != nil {
		return 0, fmt.Errorf("store: submit review: %w", err)
	}

	tx, err := d.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: submit review: begin: %w", err)
	}
	defer tx.Rollback() // no-op after Commit

	now := time.Now().UTC().Truncate(time.Second)
	for _, c := range sub.Comments {
		c.SessionID = sub.SessionID
		c.ProjectID = sub.ProjectID
		c.Source = CommentSourceAgent
		if c.CreatedAt.IsZero() {
			c.CreatedAt = now
		}
		if _, err := insertComment(tx, c); err != nil {
			return 0, fmt.Errorf("store: submit review: comment %s: %w", c.ID, err)
		}
	}
	seq, _, err := insertEvent(tx, sub.EventType, sub.ProjectID, sub.SessionID, payload, now)
	if err != nil {
		return 0, fmt.Errorf("store: submit review: event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: submit review: commit: %w", err)
	}
	return seq, nil
}

// deleteOne runs a single-row DELETE and maps an affected-rows count of
// zero to ErrNotFound.
func deleteOne(d *DB, what, query string, args ...any) error {
	res, err := d.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("store: %s: %w", what, ErrNotFound)
	}
	return nil
}
