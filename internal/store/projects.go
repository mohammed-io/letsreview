package store

import (
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// Project lifecycle states (schema §1, projects.state).
const (
	ProjectActive = "active" // fresh heartbeat from a CLI process
	ProjectStale  = "stale"  // expired by the stale reaper
	ProjectPinned = "pinned" // MCP-owned; never expires (absorbs the old Pinned bool)
)

// Sentinel errors surfaced by the store. Match with errors.Is.
var (
	// ErrNotFound is returned when a lookup misses: unknown project id or
	// path, unknown (project, branch) pair, unknown run row.
	ErrNotFound = errors.New("store: not found")
	// ErrInvalidTransition is returned by UpdatePipelineRunState when the
	// run's current state does not allow the requested one.
	ErrInvalidTransition = errors.New("store: invalid pipeline run state transition")
)

// Project mirrors schema §1 projects. State is one of the Project*
// constants; timestamps follow the package Unix-seconds convention.
type Project struct {
	ID        string
	Path      string
	State     string
	CreatedAt time.Time
	LastPing  time.Time
}

// ProjectID derives a project's stable primary key: the md5 hex of the
// absolute repo path. This is the same derivation the in-memory server uses
// today (projectID(absRepo)), so ids survive the move to SQLite unchanged.
func ProjectID(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("store: resolve project path %q: %w", path, err)
	}
	sum := md5.Sum([]byte(abs))
	return hex.EncodeToString(sum[:]), nil
}

// UpsertProject registers the repo at path with the given state and returns
// its id plus whether the row already existed. The path is absolutized
// before hashing, so every spelling of the same repo (relative, dotted)
// maps to one row and the call is idempotent per path. An existing row has
// its state and last_ping refreshed to the call's arguments: state changes
// are explicit here. Heartbeats that must leave the state alone (e.g. not
// clobber ProjectPinned set by the MCP registration) use TouchProject.
func (d *DB) UpsertProject(path, state string) (string, bool, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false, fmt.Errorf("store: resolve project path %q: %w", path, err)
	}
	sum := md5.Sum([]byte(abs))
	id := hex.EncodeToString(sum[:])

	var existed bool
	var one int
	err = d.QueryRow(`SELECT 1 FROM projects WHERE id = ?`, id).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		existed = false
	case err != nil:
		return "", false, fmt.Errorf("store: lookup project %s: %w", id, err)
	default:
		existed = true
	}

	if _, err := d.Exec(`
		INSERT INTO projects (id, path, state)
		VALUES (?, ?, ?)
		ON CONFLICT (path) DO UPDATE SET
			state = excluded.state,
			last_ping = unixepoch()
	`, id, abs, state); err != nil {
		return "", false, fmt.Errorf("store: upsert project %s: %w", abs, err)
	}
	return id, existed, nil
}

// GetProject returns the project with id, or ErrNotFound.
func (d *DB) GetProject(id string) (Project, error) {
	return scanProject(d.QueryRow(`
		SELECT id, path, state, created_at, last_ping
		FROM projects WHERE id = ?
	`, id))
}

// GetProjectByPath returns the project for path (absolutized and hashed the
// same way UpsertProject does), or ErrNotFound.
func (d *DB) GetProjectByPath(path string) (Project, error) {
	id, err := ProjectID(path)
	if err != nil {
		return Project{}, err
	}
	return d.GetProject(id)
}

// ListProjects returns all projects in registration order (oldest first,
// row id as tiebreak). Display ordering (pinned first, etc.) is a concern
// of the server adapter.
func (d *DB) ListProjects() ([]Project, error) {
	rows, err := d.Query(`
		SELECT id, path, state, created_at, last_ping
		FROM projects
		ORDER BY created_at, id
	`)
	if err != nil {
		return nil, fmt.Errorf("store: list projects: %w", err)
	}
	defer rows.Close()

	var out []Project
	for rows.Next() {
		p, err := scanProjectRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// TouchProject sets last_ping to ts (explicit for deterministic callers and
// tests). Unknown projects are ErrNotFound.
func (d *DB) TouchProject(id string, ts time.Time) error {
	return updateOne(d, "touch project", `UPDATE projects SET last_ping = ? WHERE id = ?`,
		ts.UTC().Unix(), id)
}

// SetProjectState moves the project to one of the Project* states. Values
// outside the schema's CHECK list are rejected by SQLite.
func (d *DB) SetProjectState(id, state string) error {
	return updateOne(d, "set project state", `UPDATE projects SET state = ? WHERE id = ?`,
		state, id)
}

// updateOne runs a single-row UPDATE and maps an affected-rows count of zero
// to ErrNotFound.
func updateOne(d *DB, what, query string, args ...any) error {
	res, err := d.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("store: %s: %w", what, ErrNotFound)
	}
	return nil
}

func scanProject(row *sql.Row) (Project, error) {
	var p Project
	var created, ping int64
	err := row.Scan(&p.ID, &p.Path, &p.State, &created, &ping)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Project{}, fmt.Errorf("store: %w", ErrNotFound)
	case err != nil:
		return Project{}, fmt.Errorf("store: scan project: %w", err)
	}
	p.CreatedAt = time.Unix(created, 0).UTC()
	p.LastPing = time.Unix(ping, 0).UTC()
	return p, nil
}

func scanProjectRow(row *sql.Rows) (Project, error) {
	var p Project
	var created, ping int64
	if err := row.Scan(&p.ID, &p.Path, &p.State, &created, &ping); err != nil {
		return Project{}, fmt.Errorf("store: scan project: %w", err)
	}
	p.CreatedAt = time.Unix(created, 0).UTC()
	p.LastPing = time.Unix(ping, 0).UTC()
	return p, nil
}
