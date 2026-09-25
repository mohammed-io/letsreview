package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Branch mirrors schema §1 branches. Branches are first-class rows keyed by
// (project_id, name): pipeline runs — and comments in a later ticket —
// reference them, and deleting a branch cascades its runs.
type Branch struct {
	ID         int64
	ProjectID  string
	Name       string
	CreatedAt  time.Time
	LastSeenAt time.Time
}

// UpsertBranch registers name under projectID: the first call creates the
// row, later calls refresh last_seen_at. Idempotent per (project_id, name);
// an unknown project violates the foreign key and errors.
func (d *DB) UpsertBranch(projectID, name string) (Branch, error) {
	if _, err := d.Exec(`
		INSERT INTO branches (project_id, name)
		VALUES (?, ?)
		ON CONFLICT (project_id, name) DO UPDATE SET
			last_seen_at = excluded.last_seen_at
	`, projectID, name); err != nil {
		return Branch{}, fmt.Errorf("store: upsert branch %q of %s: %w", name, projectID, err)
	}
	return d.GetBranch(projectID, name)
}

// GetBranch returns the branch row for (projectID, name), or ErrNotFound.
func (d *DB) GetBranch(projectID, name string) (Branch, error) {
	var b Branch
	var created, seen int64
	err := d.QueryRow(`
		SELECT id, project_id, name, created_at, last_seen_at
		FROM branches
		WHERE project_id = ? AND name = ?
	`, projectID, name).Scan(&b.ID, &b.ProjectID, &b.Name, &created, &seen)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Branch{}, fmt.Errorf("store: branch %q of %s: %w", name, projectID, ErrNotFound)
	case err != nil:
		return Branch{}, fmt.Errorf("store: get branch %q of %s: %w", name, projectID, err)
	}
	b.CreatedAt = time.Unix(created, 0).UTC()
	b.LastSeenAt = time.Unix(seen, 0).UTC()
	return b, nil
}
