package store

import (
	"database/sql"
	"fmt"
)

// ensureSchemaColumns brings drifted databases up to the columns the
// current code queries. Long-form columns live in 0001_init.sql; a column
// edited into that file AFTER a database already applied it never reaches
// that database — the runner records version 1 as applied and never
// replays it (the 2026-09-26 sent_at incident, where every send-to-agent
// query failed with "no such column: sent_at"). Every ensure is
// idempotent: pragma first, ALTER only when missing, so fresh databases —
// whose 0001 already contains the column — no-op.
func ensureSchemaColumns(tx *sql.Tx) error {
	for _, c := range []struct{ table, column, decl string }{
		// Agent feedback gating: when the comment was sent to the review
		// agent (QALAMIO-28).
		{"comments", "sent_at", "INTEGER"},
		// HEAD sha a pipeline run was generated from — commit-hash
		// staleness (QALAMIO-50).
		{"pipeline_runs", "head_commit", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := ensureColumn(tx, c.table, c.column, c.decl); err != nil {
			return err
		}
	}
	return nil
}

// ensureColumn adds one column when the table lacks it. A table that does
// not exist at all is skipped: production 0001 always creates these tables
// (a missing table only happens on synthetic migration sets in tests), and
// ALTER on a missing table would abort the whole migration. The
// declaration is appended verbatim to ALTER TABLE; only constant,
// reviewed strings belong here.
func ensureColumn(tx *sql.Tx, table, column, decl string) error {
	var tables int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table,
	).Scan(&tables); err != nil {
		return fmt.Errorf("store: inspect table %s: %w", table, err)
	}
	if tables == 0 {
		return nil
	}
	rows, err := tx.Query(`SELECT 1 FROM pragma_table_info(?) WHERE name = ?`, table, column)
	if err != nil {
		return fmt.Errorf("store: inspect %s.%s: %w", table, column, err)
	}
	found := rows.Next()
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: inspect %s.%s: %w", table, column, err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: inspect %s.%s: %w", table, column, err)
	}
	if found {
		return nil
	}
	if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column, decl)); err != nil {
		return fmt.Errorf("store: add %s.%s: %w", table, column, err)
	}
	return nil
}
