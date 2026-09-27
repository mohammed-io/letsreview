package store

import (
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"fmt"
)

// remapProjectIdentity is migration v5 (QALAMIO-50): project identity
// becomes path + branch. Each v1 project (md5 of path) remaps to
// md5(path + NUL + currentBranch); its children follow. Projects with no
// branch row are stale by definition and drop with their children.
//
// The projects table rebuilds (UNIQUE(path) must become UNIQUE(path,
// branch)). It runs OUTSIDE a transaction with foreign_keys off — the
// renames below keep child FK targets pointing at the name "projects"
// only in legacy_alter_table mode, and both pragmas are no-ops inside a
// transaction. The pre-migration VACUUM INTO backup covers this window.
func remapProjectIdentity(db *sql.DB) error {
	restore := func() {
		db.Exec(`PRAGMA legacy_alter_table = OFF`)
		db.Exec(`PRAGMA foreign_keys = ON`)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		return fmt.Errorf("store: disable foreign keys: %w", err)
	}
	if _, err := db.Exec(`PRAGMA legacy_alter_table = ON`); err != nil {
		restore()
		return fmt.Errorf("store: enable legacy alter: %w", err)
	}
	defer restore()
	return remapProjectIdentityTx(txFromDB(db))
}

// txFromDB wraps db in a no-op transactional shim so the remap body can
// share one code shape with transactional migrations.
type dbExecer interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
}

func txFromDB(db *sql.DB) dbExecer { return db }

func remapProjectIdentityTx(tx dbExecer) error {
	// pipeline_runs.head_commit (QALAMIO-50 commit-hash staleness) is
	// ensured at v2; this migration only rebuilds project identity.
	if _, err := tx.Exec(`CREATE TABLE projects_new (
		id         TEXT PRIMARY KEY,
		path       TEXT NOT NULL,
		branch     TEXT NOT NULL DEFAULT '',
		state      TEXT NOT NULL DEFAULT 'active'
		           CHECK (state IN ('active','stale','pinned')),
		created_at INTEGER NOT NULL DEFAULT (unixepoch()),
		last_ping  INTEGER NOT NULL DEFAULT (unixepoch())
	)`); err != nil {
		return fmt.Errorf("store: create projects_new: %w", err)
	}

	type v1Project struct {
		id, path, state string
		created, ping   int64
	}
	var all []v1Project
	rows, err := tx.Query(`SELECT id, path, state, created_at, last_ping FROM projects`)
	if err != nil {
		return fmt.Errorf("store: list projects: %w", err)
	}
	for rows.Next() {
		var p v1Project
		if err := rows.Scan(&p.id, &p.path, &p.state, &p.created, &p.ping); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan project: %w", err)
		}
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("store: iterate projects: %w", err)
	}
	rows.Close()

	type remap struct{ oldID, newID string }
	var remaps []remap
	for _, p := range all {
		var branch string
		err := tx.QueryRow(`
			SELECT name FROM branches WHERE project_id = ?
			ORDER BY last_seen_at DESC, id DESC LIMIT 1
		`, p.id).Scan(&branch)
		switch {
		case err == sql.ErrNoRows:
			continue // no branch row: stale by definition, dropped with children
		case err != nil:
			return fmt.Errorf("store: current branch of %s: %w", p.id, err)
		}
		newID := projectIdentity(p.path, branch)
		if _, err := tx.Exec(`
			INSERT INTO projects_new (id, path, branch, state, created_at, last_ping)
			VALUES (?, ?, ?, ?, ?, ?)
		`, newID, p.path, branch, p.state, p.created, p.ping); err != nil {
			return fmt.Errorf("store: insert remapped project %s: %w", newID, err)
		}
		remaps = append(remaps, remap{oldID: p.id, newID: newID})
	}

	// Legacy-mode renames (pragmas set by the wrapper) keep child FK
	// targets pointing at the name "projects" while the tables swap
	// underneath.
	if _, err := tx.Exec(`ALTER TABLE projects RENAME TO projects_v1`); err != nil {
		return fmt.Errorf("store: stage old projects: %w", err)
	}
	if _, err := tx.Exec(`ALTER TABLE projects_new RENAME TO projects`); err != nil {
		return fmt.Errorf("store: activate remapped projects: %w", err)
	}
	if _, err := tx.Exec(`CREATE UNIQUE INDEX idx_projects_path_branch ON projects(path, branch)`); err != nil {
		return fmt.Errorf("store: index project identity: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX idx_projects_path ON projects(path)`); err != nil {
		return fmt.Errorf("store: index project paths: %w", err)
	}

	// Children follow their project to the new id.
	for _, r := range remaps {
		for _, table := range []string{"branches", "pipeline_runs", "sessions", "summaries", "comments", "events"} {
			if _, err := tx.Exec(`UPDATE `+table+` SET project_id = ? WHERE project_id = ?`, r.newID, r.oldID); err != nil {
				return fmt.Errorf("store: remap %s of %s: %w", table, r.oldID, err)
			}
		}
	}
	// Branchless projects (never remapped) drop with their whole history.
	// Foreign keys are off here, so the cascade is explicit, children
	// first (events→sessions, comments→sessions, summaries→runs).
	for _, table := range []string{"events", "comments", "summaries", "sessions", "pipeline_runs", "branches"} {
		if _, err := tx.Exec(`DELETE FROM ` + table + ` WHERE project_id IN (SELECT id FROM projects_v1)`); err != nil {
			return fmt.Errorf("store: drop stale %s: %w", table, err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM projects_v1`); err != nil {
		return fmt.Errorf("store: drop stale projects: %w", err)
	}
	if _, err := tx.Exec(`DROP TABLE projects_v1`); err != nil {
		return fmt.Errorf("store: drop staged projects table: %w", err)
	}
	return nil
}

// projectIdentity hashes the identity tuple. NUL cannot appear in a
// filesystem path, so the derivation is unambiguous.
func projectIdentity(path, branch string) string {
	sum := md5.Sum([]byte(path + "\x00" + branch))
	return hex.EncodeToString(sum[:])
}
