package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mohammed-io/letsreview/internal/version"
)

// ErrNewerSchema is returned by Open when the database on disk was written
// by a newer letsreview: MAX(migrations.version) exceeds the newest version
// in the binary's embedded migration set. Opening is refused before anything
// is applied — an older binary must never guess at a schema it cannot know.
// Callers (doctor, the CLI) match it with errors.Is.
var ErrNewerSchema = errors.New("database written by a newer letsreview")

// ErrDatabaseLocked is returned by Open when another letsreview process
// still holds the database's single-owner lock (the server that opened it
// is running). The database is single-owner: stop the server, or join it
// with `letsreview -a <addr>` instead of opening the file a second time.
// Callers (doctor, the CLI) match it with errors.Is.
var ErrDatabaseLocked = errors.New("database in use")

// maxSchemaBackups is how many pre-migration backups Open keeps per
// database file; older ones are deleted after a successful snapshot.
const maxSchemaBackups = 3

// vacuumInto runs the VACUUM INTO snapshot statement. Package variable for
// tests only (same injection pattern as migrationsFS): a failing snapshot
// must abort the open, and tests need to simulate that without tampering
// with filesystem permissions that would also break the driver's pragmas.
var vacuumInto = func(d *DB, target string) error {
	_, err := d.DB.Exec(`VACUUM INTO ?`, target)
	return err
}

// lockPath is the single-owner lock sidecar of a database file.
func lockPath(dbPath string) string { return dbPath + ".lock" }

// acquireDatabaseLock opens (creating, 0600) the lock sidecar and takes an
// exclusive non-blocking flock on it. On success the returned file must be
// held for the Store's lifetime; releaseDatabaseLock frees it. On failure
// the error wraps ErrDatabaseLocked and names the owning pid when the lock
// file still carries one.
func acquireDatabaseLock(dbPath string) (*os.File, error) {
	f, err := os.OpenFile(lockPath(dbPath), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: open lock %s: %w", lockPath(dbPath), err)
	}
	owner, hasOwner := readOwnerPID(f)
	if err := flockExclusive(f); err != nil {
		f.Close()
		if hasOwner {
			return nil, fmt.Errorf("store: %w: database in use by another letsreview process (pid %d) — stop the server or join it with `letsreview -a <addr>` (%s)",
				ErrDatabaseLocked, owner, dbPath)
		}
		return nil, fmt.Errorf("store: %w: database in use by another letsreview process — stop the server or join it with `letsreview -a <addr>` (%s)",
			ErrDatabaseLocked, dbPath)
	}
	// Stamp our pid so a refused opener (and doctor) can name the owner.
	if err := f.Truncate(0); err == nil {
		if _, err := f.Seek(0, 0); err == nil {
			fmt.Fprintf(f, "%d\n", os.Getpid())
		}
	}
	return f, nil
}

// releaseDatabaseLock drops the flock and closes the lock file. Safe on a
// nil file (in-memory stores never acquire one).
func releaseDatabaseLock(f *os.File) {
	if f == nil {
		return
	}
	// Best-effort unlock: closing the fd releases the flock anyway; the
	// explicit LOCK_UN just makes the ordering obvious.
	_ = flockRelease(f)
	_ = f.Close()
}

// readOwnerPID parses the pid a previous owner stamped into the lock file.
func readOwnerPID(f *os.File) (int, bool) {
	buf := make([]byte, 32)
	n, _ := f.ReadAt(buf, 0)
	if n == 0 {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// guardSchema refuses to open a database written by a newer letsreview and
// snapshots the database before pending migrations run. Both checks are
// skipped for the in-memory database (always fresh, never shared between
// processes). current is the on-disk MAX(migrations.version) (0 on a fresh
// database), known the newest version in the embedded migration set.
func guardSchema(d *DB, current, known int64) error {
	if d.memory {
		return nil
	}
	if current > known {
		return fmt.Errorf("store: %w: database was written by a newer letsreview (binary %s knows schema %d, database is at schema %d); upgrade the binary",
			ErrNewerSchema, version.Version, known, current)
	}
	if current > 0 && current < known {
		return d.backupBeforeUpgrade(current)
	}
	return nil
}

// backupBeforeUpgrade snapshots the database with VACUUM INTO before any
// pending migration runs, then rotates old snapshots. A failure here is
// fatal for Open: never migrate without the snapshot.
func (d *DB) backupBeforeUpgrade(current int64) error {
	target := freeBackupTarget(d.path, current)
	if err := vacuumInto(d, target); err != nil {
		return fmt.Errorf("store: pre-migration backup %s: %w (refusing to migrate without a snapshot)", target, err)
	}
	// VACUUM INTO creates the file with the driver's default mode; keep
	// snapshots as restrictive as the database file itself.
	if err := os.Chmod(target, 0o600); err != nil {
		return fmt.Errorf("store: pre-migration backup %s: %w", target, err)
	}
	pruneSchemaBackups(d.path, maxSchemaBackups)
	return nil
}

// freeBackupTarget returns the first unused <db>.backup-<version>-<ts>
// name, walking the timestamp forward on a same-second collision so
// VACUUM INTO (which refuses existing targets) always gets a free path.
func freeBackupTarget(dbPath string, schemaVersion int64) string {
	ts := time.Now().Unix()
	for {
		target := fmt.Sprintf("%s.backup-%d-%d", dbPath, schemaVersion, ts)
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return target
		}
		ts++
	}
}

// pruneSchemaBackups keeps the newest keep files matching
// <db>.backup-<version>-<timestamp> and deletes the rest. Anything else in
// the directory — including files that merely start with the prefix — is
// never touched.
func pruneSchemaBackups(dbPath string, keep int) {
	matches, err := filepath.Glob(dbPath + ".backup-*")
	if err != nil {
		return
	}
	prefix := dbPath + ".backup-"
	type backup struct {
		path    string
		version int64
		ts      int64
	}
	var found []backup
	for _, m := range matches {
		version, ts, ok := parseBackupName(prefix, m)
		if !ok {
			continue
		}
		found = append(found, backup{path: m, version: version, ts: ts})
	}
	// Newest first: timestamp, then schema version (a higher version is
	// always snapshotted later, which settles same-second ties).
	sort.Slice(found, func(i, j int) bool {
		if found[i].ts != found[j].ts {
			return found[i].ts > found[j].ts
		}
		return found[i].version > found[j].version
	})
	if len(found) <= keep {
		return
	}
	for _, b := range found[keep:] {
		_ = os.Remove(b.path)
	}
}

// parseBackupName splits a backup name <prefix><version>-<timestamp> into
// its numeric parts, validating both so unrelated files sharing the prefix
// are never deleted.
func parseBackupName(prefix, path string) (version, ts int64, ok bool) {
	rest := strings.TrimPrefix(path, prefix)
	dash := strings.LastIndex(rest, "-")
	if dash < 0 {
		return 0, 0, false
	}
	ts, err := strconv.ParseInt(rest[dash+1:], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	version, err = strconv.ParseInt(rest[:dash], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return version, ts, true
}
