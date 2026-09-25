package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Diagram persistence bounds mirror internal/layergen's DecodeDiagrams
// validation so a stored row set can never violate what the generator
// enforces. Counts only: text-length semantics stay in layergen; the store
// checks structure and emptiness.
const (
	maxDiagramsPerCall = 3
	maxDiagramParts    = 8
	maxDiagramMessages = 16
)

// DiagramDetail mirrors the wire JSON of one sequence diagram
// (changestack.DiagramDetailIn) without importing it: this package stays
// dependency-free and the server adapter converts at the boundary.
type DiagramDetail struct {
	Title        string           `json:"title"`
	Participants []string         `json:"participants"`
	Messages     []DiagramMessage `json:"messages"`
}

// DiagramMessage mirrors the wire JSON of one arrow in a sequence diagram
// (changestack.DiagramMessageIn). From/To index into the owning diagram's
// Participants; Self marks a reflexive arrow and is omitted when false,
// matching the frontend's optional `self` field.
type DiagramMessage struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Label string `json:"label"`
	Self  bool   `json:"self,omitempty"`
}

// validateDiagramSet enforces the generator caps before anything is written:
// 1-3 diagrams per call, 2-8 participants, 1-16 messages, in-range message
// indexes, non-empty titles.
func validateDiagramSet(diagrams []DiagramDetail) error {
	if len(diagrams) == 0 {
		return errors.New("store: save diagrams: empty diagrams set")
	}
	if len(diagrams) > maxDiagramsPerCall {
		return fmt.Errorf("store: save diagrams: %d diagrams per call (max %d)", len(diagrams), maxDiagramsPerCall)
	}
	for _, dia := range diagrams {
		if strings.TrimSpace(dia.Title) == "" {
			return fmt.Errorf("store: save diagrams: empty diagram title")
		}
		if len(dia.Participants) < 2 || len(dia.Participants) > maxDiagramParts {
			return fmt.Errorf("store: save diagrams: diagram %q needs 2-%d participants, got %d",
				dia.Title, maxDiagramParts, len(dia.Participants))
		}
		if len(dia.Messages) == 0 || len(dia.Messages) > maxDiagramMessages {
			return fmt.Errorf("store: save diagrams: diagram %q needs 1-%d messages, got %d",
				dia.Title, maxDiagramMessages, len(dia.Messages))
		}
		for _, msg := range dia.Messages {
			if msg.From < 0 || msg.From >= len(dia.Participants) || msg.To < 0 || msg.To >= len(dia.Participants) {
				return fmt.Errorf("store: save diagrams: diagram %q message indexes out of range", dia.Title)
			}
		}
	}
	return nil
}

// SaveDiagrams stores one layer's sequence diagrams for a pipeline run.
//
// The generator caps are enforced first, so a rejected call writes nothing;
// then the call is an idempotent REPLACE per (pipeline run, layer): existing
// rows for that pair are deleted (participants and messages follow via
// cascade) and the slice is inserted fresh with sort_order = slice index.
// Unknown run rows are ErrNotFound.
func (d *DB) SaveDiagrams(runRowID int64, layerID int, diagrams []DiagramDetail) error {
	if err := validateDiagramSet(diagrams); err != nil {
		return err
	}

	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("store: begin diagram save: %w", err)
	}
	defer tx.Rollback() // no-op after Commit

	var one int64
	err = tx.QueryRow(`SELECT 1 FROM pipeline_runs WHERE id = ?`, runRowID).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("store: run row %d: %w", runRowID, ErrNotFound)
	case err != nil:
		return fmt.Errorf("store: read run row %d: %w", runRowID, err)
	}

	if _, err := tx.Exec(`DELETE FROM diagrams WHERE pipeline_run_id = ? AND layer_id = ?`,
		runRowID, layerID); err != nil {
		return fmt.Errorf("store: clear diagrams of run %d layer %d: %w", runRowID, layerID, err)
	}

	for i, dia := range diagrams {
		res, err := tx.Exec(`
			INSERT INTO diagrams (pipeline_run_id, layer_id, title, sort_order)
			VALUES (?, ?, ?, ?)
		`, runRowID, layerID, dia.Title, i)
		if err != nil {
			return fmt.Errorf("store: insert diagram %q: %w", dia.Title, err)
		}
		diagramID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("store: insert diagram %q: row id: %w", dia.Title, err)
		}
		for j, name := range dia.Participants {
			if _, err := tx.Exec(`
				INSERT INTO diagram_participants (diagram_id, name, sort_order)
				VALUES (?, ?, ?)
			`, diagramID, name, j); err != nil {
				return fmt.Errorf("store: insert participant %q: %w", name, err)
			}
		}
		for j, msg := range dia.Messages {
			self := 0
			if msg.Self {
				self = 1
			}
			if _, err := tx.Exec(`
				INSERT INTO diagram_messages (diagram_id, from_idx, to_idx, label, self, sort_order)
				VALUES (?, ?, ?, ?, ?, ?)
			`, diagramID, msg.From, msg.To, msg.Label, self, j); err != nil {
				return fmt.Errorf("store: insert message %q: %w", msg.Label, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit diagram save for run %d layer %d: %w", runRowID, layerID, err)
	}
	return nil
}

// LoadLayerDiagrams returns one layer's stored diagrams with participants
// and messages ordered by sort_order. A run+layer pair with no stored
// diagrams yields an empty, non-nil slice and a nil error: lookups here are
// by content, not row identity, and layers legitimately have zero diagrams,
// so JSON consumers get [] rather than a miss.
func (d *DB) LoadLayerDiagrams(runRowID int64, layerID int) ([]DiagramDetail, error) {
	rows, err := d.Query(`
		SELECT id, title
		FROM diagrams
		WHERE pipeline_run_id = ? AND layer_id = ?
		ORDER BY sort_order
	`, runRowID, layerID)
	if err != nil {
		return nil, fmt.Errorf("store: load diagrams of run %d layer %d: %w", runRowID, layerID, err)
	}
	type diagramRow struct {
		id  int64
		dia DiagramDetail
	}
	var found []diagramRow
	for rows.Next() {
		var dr diagramRow
		if err := rows.Scan(&dr.id, &dr.dia.Title); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: scan diagram of run %d layer %d: %w", runRowID, layerID, err)
		}
		found = append(found, dr)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("store: load diagrams of run %d layer %d: %w", runRowID, layerID, err)
	}
	rows.Close() // before the per-diagram queries: :memory: pools one connection

	out := make([]DiagramDetail, 0, len(found))
	for _, dr := range found {
		dia := dr.dia
		dia.Participants, err = loadDiagramParticipants(d, dr.id)
		if err != nil {
			return nil, err
		}
		dia.Messages, err = loadDiagramMessages(d, dr.id)
		if err != nil {
			return nil, err
		}
		out = append(out, dia)
	}
	return out, nil
}

func loadDiagramParticipants(d *DB, diagramID int64) ([]string, error) {
	rows, err := d.Query(`
		SELECT name
		FROM diagram_participants
		WHERE diagram_id = ?
		ORDER BY sort_order
	`, diagramID)
	if err != nil {
		return nil, fmt.Errorf("store: load participants of diagram %d: %w", diagramID, err)
	}
	defer rows.Close()

	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("store: scan participant of diagram %d: %w", diagramID, err)
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func loadDiagramMessages(d *DB, diagramID int64) ([]DiagramMessage, error) {
	rows, err := d.Query(`
		SELECT from_idx, to_idx, label, self
		FROM diagram_messages
		WHERE diagram_id = ?
		ORDER BY sort_order
	`, diagramID)
	if err != nil {
		return nil, fmt.Errorf("store: load messages of diagram %d: %w", diagramID, err)
	}
	defer rows.Close()

	messages := []DiagramMessage{}
	for rows.Next() {
		var msg DiagramMessage
		var self int64
		if err := rows.Scan(&msg.From, &msg.To, &msg.Label, &self); err != nil {
			return nil, fmt.Errorf("store: scan message of diagram %d: %w", diagramID, err)
		}
		msg.Self = self != 0
		messages = append(messages, msg)
	}
	return messages, rows.Err()
}

// DeleteDiagramsForRun removes every diagram (with its participants and
// messages, via cascade) stored for the run. Deleting a run row itself
// cascades already; this is for clearing a run's diagrams while the run
// survives. No rows deleted is ErrNotFound, like the other delete helpers.
func (d *DB) DeleteDiagramsForRun(runRowID int64) error {
	return deleteOne(d, "delete diagrams",
		`DELETE FROM diagrams WHERE pipeline_run_id = ?`, runRowID)
}
