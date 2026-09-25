// Package store provides SQLite-backed persistence for letsreview.
//
// It uses database/sql with the pure-Go modernc.org/sqlite driver (no CGO)
// and keeps the schema vanilla SQLite, so database files remain
// byte-compatible with libSQL.
//
// # Location
//
// Open resolves its argument in this order: an explicit path wins; otherwise
// the LETSREVIEW_DB environment variable; otherwise the default
// ~/.letsreview/letsreview.db. The directory is created 0700 when missing and
// the database file is kept 0600. The special path ":memory:" (or
// LETSREVIEW_DB=:memory:) opens a shared-cache in-memory database capped to a
// single pooled connection, which is useful for ephemeral stores and tests.
//
// # Timestamps
//
// Timestamp convention for every table in this milestone: timestamps are
// INTEGER Unix-epoch seconds in UTC. Nullable timestamp columns stay NULL
// until the event they represent happens. Go converts with time.Unix(sec, 0).
package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver
)

// driverName is the database/sql driver registered by modernc.org/sqlite.
const driverName = "sqlite"

// EnvDB names the environment variable that overrides the default database
// location when Open is called with an empty path.
const EnvDB = "LETSREVIEW_DB"

// memoryPath opens a shared-cache in-memory database. Without cache=shared
// every pooled connection would get its own empty memory database; without
// the single-connection cap below the pool could drop the data entirely.
const memoryPath = ":memory:"

// pragmaParams are applied by the driver on every new connection
// (busy_timeout, journal_mode and synchronous would otherwise only cover the
// one connection that happened to run them).
const pragmaParams = "_pragma=busy_timeout(5000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=foreign_keys(ON)" +
	"&_pragma=synchronous(NORMAL)"

// DB is a handle to the letsreview SQLite database. It embeds *sql.DB, so the
// full database/sql surface (Query, Exec, Begin, ...) is available directly.
//
// A file-backed DB also holds the single-owner flock acquired by Open in
// lock; Close releases it. In-memory DBs keep lock nil.
type DB struct {
	*sql.DB
	path   string
	memory bool
	lock   *os.File
}

// Open opens (creating if needed) the database at path and applies pending
// migrations. Re-opening an already-migrated database applies nothing.
//
// An empty path falls back to EnvDB and then to
// ~/.letsreview/letsreview.db. ":memory:" maps to a shared-cache in-memory
// database with the pool capped to one connection.
//
// # Safety net (file-backed databases only)
//
//   - Single-owner lock: Open takes an exclusive non-blocking flock on
//     "<db path>.lock" and holds it until Close. A second opener fails fast
//     with an error wrapping ErrDatabaseLocked.
//   - Version guard: a database whose schema is newer than the binary's
//     embedded migration set is refused with an error wrapping
//     ErrNewerSchema, before anything is written.
//   - Pre-migration backup: when migrations are pending,
//     `VACUUM INTO <db path>.backup-<version>-<ts>` snapshots the database
//     first; the newest three snapshots are kept. A failed snapshot aborts
//     the open — never migrate without one.
func Open(path string) (*DB, error) {
	resolved, err := resolvePath(path)
	if err != nil {
		return nil, err
	}
	memory := resolved == memoryPath
	if !memory {
		if err := prepareFile(resolved); err != nil {
			return nil, err
		}
	}
	d := &DB{path: resolved, memory: memory}
	if !memory {
		// Fail before the driver even touches the file: the second
		// opener must not race the owner's WAL.
		lockFile, err := acquireDatabaseLock(resolved)
		if err != nil {
			return nil, err
		}
		d.lock = lockFile
	}
	release := func() {
		releaseDatabaseLock(d.lock)
		d.lock = nil
	}
	dsn := "file:" + url.PathEscape(resolved) + "?" + pragmaParams
	if memory {
		dsn = "file::memory:?" + "cache=shared&" + pragmaParams
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		release()
		return nil, fmt.Errorf("store: open %s: %w", resolved, err)
	}
	d.DB = db
	if memory {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	}
	if err := db.Ping(); err != nil {
		d.Close()
		return nil, fmt.Errorf("store: ping %s: %w", resolved, err)
	}
	if err := d.migrate(); err != nil {
		d.Close()
		return nil, err
	}
	if !memory {
		if err := enforceSidecarPerms(resolved); err != nil {
			d.Close()
			return nil, err
		}
	}
	return d, nil
}

// Close closes the database and releases the single-owner lock. It shadows
// the embedded *sql.DB Close for exactly that release step.
func (d *DB) Close() error {
	err := d.DB.Close()
	releaseDatabaseLock(d.lock)
	d.lock = nil
	return err
}

// Path reports the resolved database path (":memory:" in memory mode).
func (d *DB) Path() string { return d.path }

// InMemory reports whether the database is the shared-cache in-memory one.
func (d *DB) InMemory() bool { return d.memory }

// resolvePath maps an empty path to EnvDB and then to the default
// ~/.letsreview/letsreview.db. Non-empty paths are returned unchanged.
func resolvePath(path string) (string, error) {
	if path != "" {
		return path, nil
	}
	if env := os.Getenv(EnvDB); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", fmt.Errorf("store: no database path (set %s or pass a path): %w", EnvDB, err)
	}
	return filepath.Join(home, ".letsreview", "letsreview.db"), nil
}

// prepareFile creates the database parent directory (0700) when missing and
// the database file itself (0600) before the driver touches it. Existing
// directory permissions are left untouched: the directory may be shared (e.g.
// LETSREVIEW_DB=/tmp/x.db) and we must never chmod directories we did not
// create.
func prepareFile(path string) error {
	dir := filepath.Dir(path)
	if dir != "." {
		if _, err := os.Stat(dir); err != nil {
			if !os.IsNotExist(err) {
				return fmt.Errorf("store: stat %s: %w", dir, err)
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("store: create %s: %w", dir, err)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				return fmt.Errorf("store: chmod %s: %w", dir, err)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("store: create %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("store: create %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("store: chmod %s: %w", path, err)
	}
	return nil
}

// enforceSidecarPerms keeps the WAL and shared-memory sidecar files as
// restrictive as the database file itself. Sidecars may not exist yet; that
// is not an error.
func enforceSidecarPerms(path string) error {
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := path + suffix
		if _, err := os.Stat(sidecar); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("store: stat %s: %w", sidecar, err)
		}
		if err := os.Chmod(sidecar, 0o600); err != nil {
			return fmt.Errorf("store: chmod %s: %w", sidecar, err)
		}
	}
	return nil
}
