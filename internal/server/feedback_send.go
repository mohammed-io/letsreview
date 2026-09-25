package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/mohammed-io/letsreview/internal/layergen"
	"github.com/mohammed-io/letsreview/internal/store"
)

// The agent feedback loop: the reviewer gates which comments reach the
// review agent ("Send to agent" in the UI), the agent reads them with the
// MCP get_feedback tool, applies the requested changes, and closes each
// comment with mark_feedback_applied. The events table carries the two
// loop announcements (feedback_sent, feedback_applied) so the UI feed and
// the agent's event poll observe the same history, and comments.sent_at is
// the gate: get_feedback never sees a comment the reviewer did not send.

// Review event types published by the feedback loop, stored in
// events.type alongside the store's own event constants.
const (
	EventFeedbackSent    = "feedback_sent"
	EventFeedbackApplied = "feedback_applied"
)

// Session staleness statuses served by the feedback API and computed by
// the shared StalenessFor helper (QALAMIO-29 completes the rule set).
const (
	StalenessFresh       = "fresh"
	StalenessDiffChanged = "diff_changed"
	StalenessSuperseded  = "superseded"
)

// Per-comment status values on the pending feedback wire shape.
const (
	CommentStatusFresh = "fresh"
	CommentStatusStale = "stale"
)

// StalenessFor classifies a session's feedback against the project's live
// state — the shared staleness definition the feedback API serves and the
// MCP layer passes through:
//
//   - superseded: a newer session exists for the project (ListSessions is
//     newest-first), so the agent should work on the latest review.
//   - diff_changed: the live diff no longer renders as the diff the
//     session was created against — including when nothing renders at all,
//     i.e. the reviewed changes are gone — so line anchors may be stale.
//   - fresh: neither condition holds.
func (s *Server) StalenessFor(r *http.Request, projectID string, session store.Session) string {
	if sessions, err := s.store.db.ListSessions(projectID); err == nil && len(sessions) > 0 && sessions[0].ID != session.ID {
		return StalenessSuperseded
	}
	if live, ok := s.currentDiffHash(r, projectID); ok {
		if live != layergen.HashDiff(session.Diff) {
			return StalenessDiffChanged
		}
		return StalenessFresh
	}
	return StalenessDiffChanged
}

// sentComment is the wire shape of one gated comment, on the send response
// and inside the feedback_sent event payload.
type sentComment struct {
	ID        string    `json:"id"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	SentAt    time.Time `json:"sentAt"`
}

// projectSendFeedbackToAgent adapts the route to the project-scoped helper.
func (s *Server) projectSendFeedbackToAgent(w http.ResponseWriter, r *http.Request) {
	s.sendFeedbackToFor(w, r, r.PathValue("projectID"))
}

// sendFeedbackToFor gates human comments to the review agent: every named
// comment is stamped with sent_at (the gate get_feedback reads) and ONE
// feedback_sent event carries the batch — ids plus full comment objects —
// to the event log. Unknown or foreign comment ids fail the whole request;
// already-sent or resolved comments are skipped, so a retried send stays
// idempotent.
func (s *Server) sendFeedbackToFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	_, comments, ok := s.sessionRow(projectID, sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	var req struct {
		CommentIDs []string `json:"commentIds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	byID := make(map[string]store.Comment, len(comments))
	for _, c := range comments {
		byID[c.ID] = c
	}
	alreadySent, err := sentIDsBySession(s.store.db, sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	now := time.Now().UTC()
	sent := make([]sentComment, 0, len(req.CommentIDs))
	sentIDs := make([]string, 0, len(req.CommentIDs))
	skipped := []string{}
	for _, id := range req.CommentIDs {
		comment, ok := byID[id]
		if !ok {
			writeError(w, http.StatusNotFound, fmt.Errorf("comment %s not found in session %s", id, sessionID))
			return
		}
		// Resolved comments need no agent, and re-sending is a no-op.
		if comment.Resolved || alreadySent[id] {
			skipped = append(skipped, id)
			continue
		}
		if _, err := s.store.db.Exec(
			`UPDATE comments SET sent_at = ? WHERE id = ?`, now.Unix(), id,
		); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		sent = append(sent, sentComment{
			ID:        comment.ID,
			FilePath:  comment.FilePath,
			StartLine: comment.StartLine,
			EndLine:   comment.EndLine,
			Body:      comment.Body,
			CreatedAt: comment.CreatedAt,
			SentAt:    now,
		})
		sentIDs = append(sentIDs, id)
	}

	if len(sent) > 0 {
		if err := s.publishFeedbackSent(projectID, sessionID, sentIDs, sent, now); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "sent",
		"sessionId":    sessionID,
		"sent":         sentIDs,
		"skipped":      skipped,
		"commentCount": len(sent),
		"sentAt":       now,
	})
}

// publishFeedbackSent appends the batch's single feedback_sent event and
// wakes in-process event waiters, mirroring PublishReviewEvent.
func (s *Server) publishFeedbackSent(projectID, sessionID string, ids []string, sent []sentComment, now time.Time) error {
	payload, err := json.Marshal(map[string]any{"commentIds": ids, "comments": sent})
	if err != nil {
		return fmt.Errorf("encode feedback_sent payload: %w", err)
	}
	seq, err := s.store.db.PublishEvent(EventFeedbackSent, projectID, sessionID, payload)
	if err != nil {
		return fmt.Errorf("publish feedback_sent: %w", err)
	}
	s.store.notify(ReviewEvent{
		Seq: seq, Type: EventFeedbackSent,
		ProjectID: projectID, SessionID: sessionID, CreatedAt: now,
	})
	return nil
}

// PendingComment is one gated comment as the MCP get_feedback tool reads
// it. Status collapses the session staleness to fresh|stale: anything but
// a fresh session means the anchors may have moved.
type PendingComment struct {
	ID        string    `json:"id"`
	FilePath  string    `json:"filePath"`
	StartLine int       `json:"startLine"`
	EndLine   int       `json:"endLine"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	SentAt    time.Time `json:"sentAt"`
	Status    string    `json:"status"`
}

// PendingFeedback is the GET .../feedback/pending response: exactly the
// comments that passed the gate (sent_at set, still unresolved), with the
// session's staleness verdict and AI summary as context.
type PendingFeedback struct {
	SessionID string           `json:"sessionId"`
	Staleness string           `json:"staleness"`
	Summary   string           `json:"summary,omitempty"`
	Comments  []PendingComment `json:"comments"`
}

// projectPendingFeedback adapts the route to the project-scoped helper.
func (s *Server) projectPendingFeedback(w http.ResponseWriter, r *http.Request) {
	s.pendingFeedbackFor(w, r, r.PathValue("projectID"))
}

// pendingFeedbackFor serves the session's gated feedback queue. The gate
// lives in the WHERE clause: only sent_at IS NOT NULL AND resolved = 0
// rows leave the server, so an agent polling this endpoint can never see
// (or resolve) comments the reviewer kept to themselves.
func (s *Server) pendingFeedbackFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	row, _, ok := s.sessionRow(projectID, sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	comments, err := pendingComments(s.store.db, sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	staleness := s.StalenessFor(r, projectID, row)
	status := CommentStatusStale
	if staleness == StalenessFresh {
		status = CommentStatusFresh
	}
	for i := range comments {
		comments[i].Status = status
	}

	writeJSON(w, http.StatusOK, PendingFeedback{
		SessionID: sessionID,
		Staleness: staleness,
		Summary:   row.Summary,
		Comments:  comments,
	})
}

// pendingComments reads the gated queue: sent, unresolved, chronological.
func pendingComments(db *store.DB, sessionID string) ([]PendingComment, error) {
	rows, err := db.Query(`
		SELECT id, file_name, from_line, to_line, body, created_at, sent_at
		FROM comments
		WHERE session_id = ? AND sent_at IS NOT NULL AND resolved = 0
		ORDER BY created_at, rowid
	`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []PendingComment{}
	for rows.Next() {
		var c PendingComment
		var created, sentAt int64
		if err := rows.Scan(&c.ID, &c.FilePath, &c.StartLine, &c.EndLine, &c.Body, &created, &sentAt); err != nil {
			return nil, err
		}
		c.CreatedAt = time.Unix(created, 0).UTC()
		c.SentAt = time.Unix(sentAt, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

// sentIDsBySession maps the session's already-gated comment ids.
func sentIDsBySession(db *store.DB, sessionID string) (map[string]bool, error) {
	rows, err := db.Query(
		`SELECT id FROM comments WHERE session_id = ? AND sent_at IS NOT NULL`, sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sent := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		sent[id] = true
	}
	return sent, rows.Err()
}

// stampSentAt decorates the session's wire feedback with gate state, so
// the UI can show which comments already reached the agent. Best-effort:
// a failed read logs and leaves SentAt unset rather than failing the
// session response over decoration.
func (s *Server) stampSentAt(feedback []Feedback) {
	if len(feedback) == 0 {
		return
	}
	sent, err := sentAtBySession(s.store.db, feedback[0].SessionID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "letsreview: list sent comments: %v\n", err)
		return
	}
	for i := range feedback {
		if ts, ok := sent[feedback[i].ID]; ok {
			t := ts
			feedback[i].SentAt = &t
		}
	}
}

// sentAtBySession maps comment id -> sent_at for the session's gated rows.
func sentAtBySession(db *store.DB, sessionID string) (map[string]time.Time, error) {
	rows, err := db.Query(
		`SELECT id, sent_at FROM comments WHERE session_id = ? AND sent_at IS NOT NULL`, sessionID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	sent := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		sent[id] = time.Unix(at, 0).UTC()
	}
	return sent, rows.Err()
}

// feedbackAppliedPayload is the JSON stored in a feedback_applied
// event's payload.
type feedbackAppliedPayload struct {
	CommentID string `json:"commentId"`
	Note      string `json:"note,omitempty"`
}

// AppliedFeedback is one recorded apply note as the UI reads it.
type AppliedFeedback struct {
	CommentID string    `json:"commentId"`
	Note      string    `json:"note,omitempty"`
	Seq       int64     `json:"seq"`
	AppliedAt time.Time `json:"appliedAt"`
}

// projectFeedbackApplied adapts the route to the project-scoped helper.
func (s *Server) projectFeedbackApplied(w http.ResponseWriter, r *http.Request) {
	s.markFeedbackAppliedFor(w, r, r.PathValue("projectID"))
}

// markFeedbackAppliedFor records the agent's apply note for one comment as
// a feedback_applied event — the "applied by agent: <note>" line in the
// UI's comment feed. Resolution itself stays with the existing resolve
// endpoint; this only records the note, so the MCP tool calls both.
func (s *Server) markFeedbackAppliedFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	feedbackID := r.PathValue("feedbackID")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}
	comment, err := s.store.db.GetComment(feedbackID)
	if err != nil || comment.SessionID != sessionID || comment.ProjectID != projectID {
		writeError(w, http.StatusNotFound, errors.New("feedback not found"))
		return
	}

	var req struct {
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	payload, err := json.Marshal(feedbackAppliedPayload{CommentID: feedbackID, Note: req.Note})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	now := time.Now().UTC()
	seq, err := s.store.db.PublishEvent(EventFeedbackApplied, projectID, sessionID, payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.store.notify(ReviewEvent{
		Seq: seq, Type: EventFeedbackApplied,
		ProjectID: projectID, SessionID: sessionID, CreatedAt: now,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "recorded", "commentId": feedbackID, "seq": seq,
	})
}

// projectListAppliedFeedback adapts the route to the project-scoped helper.
func (s *Server) projectListAppliedFeedback(w http.ResponseWriter, r *http.Request) {
	s.listAppliedFeedbackFor(w, r, r.PathValue("projectID"))
}

// listAppliedFeedbackFor lists the session's feedback_applied events in
// sequence order — the UI's per-comment "applied by agent" notes.
func (s *Server) listAppliedFeedbackFor(w http.ResponseWriter, r *http.Request, projectID string) {
	sessionID := r.PathValue("id")
	if _, _, ok := s.sessionRow(projectID, sessionID); !ok {
		writeError(w, http.StatusNotFound, errors.New("session not found"))
		return
	}

	rows, err := s.store.db.ListEventsBySession(sessionID, 0)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	out := []AppliedFeedback{}
	for _, row := range rows {
		if row.Type != EventFeedbackApplied {
			continue
		}
		var payload feedbackAppliedPayload
		if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.CommentID == "" {
			fmt.Fprintf(os.Stderr, "letsreview: decode feedback_applied event %d: %v\n", row.Seq, err)
			continue
		}
		out = append(out, AppliedFeedback{
			CommentID: payload.CommentID,
			Note:      payload.Note,
			Seq:       row.Seq,
			AppliedAt: row.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, out)
}
