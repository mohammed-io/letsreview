package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mohammed-io/letsreview/internal/version"
)

// The safety-net test scripts: 0001 creates the base table, later versions
// extend it. Every upgrade path in this file goes v1 -> vN over the same
// database file.
var (
	scriptV1 = "CREATE TABLE IF NOT EXISTS base (v INTEGER); INSERT INTO base VALUES (1);"
	scriptV2 = "ALTER TABLE base ADD COLUMN extra TEXT; INSERT INTO base VALUES (2, 'two');"
	scriptV3 = "INSERT INTO base (v, extra) VALUES (3, 'three');"
	scriptV4 = "INSERT INTO base (v, extra) VALUES (4, 'four');"
	scriptV5 = "INSERT INTO base (v, extra) VALUES (5, 'five');"
)

func scripts(versions ...string) map[string]string {
	all := map[string]string{
		"0001_base.sql":  scriptV1,
		"0002_extra.sql": scriptV2,
		"0003_row3.sql":  scriptV3,
		"0004_row4.sql":  scriptV4,
		"0005_row5.sql":  scriptV5,
	}
	out := map[string]string{}
	for _, v := range versions {
		out[v] = all[v]
	}
	return out
}

// backupsOf lists the pre-migration backup files of a database path.
func backupsOf(t *testing.T, dbPath string) []string {
	t.Helper()
	matches, err := filepath.Glob(dbPath + ".backup-*")
	if err != nil {
		t.Fatalf("glob backups: %v", err)
	}
	return matches
}

// sqliteMagic reads the header a real SQLite file starts with.
func sqliteMagic(t *testing.T, path string) string {
	t.Helper()
	header := make([]byte, 16)
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	if _, err := f.Read(header); err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(header)
}

func TestPreMigrationBackup(t *testing.T) {
	t.Run("upgrade snapshots the database before migrating", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.db")
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
		first := openAt(t, path, nil)
		if err := first.Close(); err != nil {
			t.Fatalf("close v1 store: %v", err)
		}
		if got := backupsOf(t, path); len(got) != 0 {
			t.Fatalf("v1 open must not snapshot, got %v", got)
		}

		second := openAt(t, path, mapFS(scripts("0001_base.sql", "0002_extra.sql")))

		backups := backupsOf(t, path)
		if len(backups) != 1 {
			t.Fatalf("upgrade must create exactly one snapshot, got %v", backups)
		}
		name := filepath.Base(backups[0])
		if !strings.HasPrefix(name, "x.db.backup-1-") {
			t.Fatalf("snapshot must be named <db>.backup-<currentVersion>-<ts>, got %q", name)
		}
		info, err := os.Stat(backups[0])
		if err != nil {
			t.Fatalf("stat snapshot: %v", err)
		}
		if info.Size() < 4096 {
			t.Fatalf("snapshot implausibly small: %d bytes", info.Size())
		}
		if magic := sqliteMagic(t, backups[0]); !strings.HasPrefix(magic, "SQLite format 3") {
			t.Fatalf("snapshot is not a SQLite database, header %q", magic)
		}
		assertFileMode(t, backups[0], 0o600)
		if got := mustVersion(t, second); got != 2 {
			t.Fatalf("Version() after upgrade = %d, want 2", got)
		}
		if err := second.Close(); err != nil {
			t.Fatalf("close upgraded store: %v", err)
		}

		// Reopening with nothing pending must not add another snapshot.
		reopened := openAt(t, path, mapFS(scripts("0001_base.sql", "0002_extra.sql")))
		defer reopened.Close()
		if got := backupsOf(t, path); len(got) != 1 {
			t.Fatalf("reopen without pending migrations must not snapshot, got %v", got)
		}
	})

	t.Run("fresh file and in-memory opens skip the snapshot", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "fresh.db")
		db := openAt(t, path, mapFS(scripts("0001_base.sql", "0002_extra.sql")))
		defer db.Close()
		if got := backupsOf(t, path); len(got) != 0 {
			t.Fatalf("fresh open (version 0) must not snapshot, got %v", got)
		}

		mem := openAt(t, ":memory:", mapFS(scripts("0001_base.sql")))
		defer mem.Close()
		if !mem.InMemory() || mem.Path() != ":memory:" {
			t.Fatalf("expected in-memory mode, got path %q", mem.Path())
		}
	})
}

func TestBackupRotationKeepsNewestThree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	upgrade := func(to ...string) *DB {
		t.Helper()
		db, err := Open(path)
		if err != nil {
			t.Fatalf("open up to %v: %v", to, err)
		}
		return db
	}

	swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
	if err := upgrade().Close(); err != nil {
		t.Fatalf("seed v1: %v", err)
	}

	// Four consecutive upgrades create four snapshots; only the newest
	// three survive (the v1 snapshot is rotated away).
	for _, round := range [][]string{
		{"0001_base.sql", "0002_extra.sql"},
		{"0001_base.sql", "0002_extra.sql", "0003_row3.sql"},
		{"0001_base.sql", "0002_extra.sql", "0003_row3.sql", "0004_row4.sql"},
		{"0001_base.sql", "0002_extra.sql", "0003_row3.sql", "0004_row4.sql", "0005_row5.sql"},
	} {
		swapMigrationsFS(t, mapFS(scripts(round...)))
		if err := upgrade(round...).Close(); err != nil {
			t.Fatalf("upgrade round %d: %v", len(round), err)
		}
	}

	backups := backupsOf(t, path)
	if len(backups) != 3 {
		t.Fatalf("rotation must keep 3 snapshots, got %d: %v", len(backups), backups)
	}
	for _, stale := range backups {
		if strings.Contains(stale, ".backup-1-") {
			t.Fatalf("oldest (v1) snapshot must be rotated away, still present: %s", stale)
		}
	}
	kept := map[string]bool{}
	for _, b := range backups {
		kept[filepath.Base(b)] = true
	}
	for _, want := range []int{2, 3, 4} {
		prefix := fmt.Sprintf("x.db.backup-%d-", want)
		found := false
		for name := range kept {
			if strings.HasPrefix(name, prefix) {
				found = true
			}
		}
		if !found {
			t.Fatalf("snapshot of v%d missing from %v", want, kept)
		}
	}
}

// swapVacuumInto replaces the snapshot statement for the duration of the
// test, the same way swapMigrationsFS replaces the script source.
func swapVacuumInto(t *testing.T, impl func(d *DB, target string) error) {
	t.Helper()
	prev := vacuumInto
	vacuumInto = impl
	t.Cleanup(func() { vacuumInto = prev })
}

func TestBackupFailureAbortsOpen(t *testing.T) {
	realVacuumInto := vacuumInto
	path := filepath.Join(t.TempDir(), "x.db")
	swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
	first := openAt(t, path, nil)
	if err := first.Close(); err != nil {
		t.Fatalf("close v1 store: %v", err)
	}

	// A failing snapshot (e.g. unwritable target, full disk) must abort
	// the open: never migrate without the backup.
	swapVacuumInto(t, func(d *DB, target string) error {
		return errors.New("injected: cannot write snapshot")
	})
	swapMigrationsFS(t, mapFS(scripts("0001_base.sql", "0002_extra.sql")))
	db, err := Open(path)
	if err == nil {
		db.Close()
		t.Fatal("open succeeded despite failing backup, want abort")
	}
	if !strings.Contains(err.Error(), "backup") {
		t.Fatalf("error %q must name the failed backup", err)
	}
	if got := backupsOf(t, path); len(got) != 0 {
		t.Fatalf("failed backup must leave no snapshot behind, got %v", got)
	}

	// Nothing was applied: the database is still at v1 and an older
	// binary opens it without complaint, v1 data intact.
	swapVacuumInto(t, realVacuumInto) // restore the real statement
	swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
	inspected := openAt(t, path, nil)
	defer inspected.Close()
	if got := mustVersion(t, inspected); got != 1 {
		t.Fatalf("Version() after aborted open = %d, want 1 (no migration may run without its snapshot)", got)
	}
	if got := mustCount(t, inspected, `SELECT COUNT(*) FROM base`); got != 1 {
		t.Fatalf("base rows = %d, want 1 (v1 data intact)", got)
	}
}

func TestVersionGuardRefusesNewerDatabase(t *testing.T) {
	t.Run("database older than the binary opens fine", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "old.db")
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
		first := openAt(t, path, nil)
		if err := first.Close(); err != nil {
			t.Fatalf("close v1 store: %v", err)
		}
		db := openAt(t, path, mapFS(scripts("0001_base.sql", "0002_extra.sql", "0003_row3.sql")))
		defer db.Close()
		if got := mustVersion(t, db); got != 3 {
			t.Fatalf("Version() = %d, want 3 (pending migrations applied)", got)
		}
	})

	t.Run("hand-bumped version past the binary is refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "future.db")
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
		writer := openAt(t, path, nil)
		// Simulate a database a newer letsreview wrote: a version row the
		// binary's migration set does not know.
		if _, err := writer.Exec(
			`INSERT INTO migrations (version, name, applied_at) VALUES (99, '0099_future.sql', 0)`,
		); err != nil {
			t.Fatalf("hand-bump version: %v", err)
		}
		if err := writer.Close(); err != nil {
			t.Fatalf("close writer: %v", err)
		}

		_, err := Open(path) // full binary FS still stops at 0005
		if err == nil {
			t.Fatal("open succeeded on hand-bumped database, want ErrNewerSchema")
		}
		if !errors.Is(err, ErrNewerSchema) {
			t.Fatalf("error %v is not ErrNewerSchema", err)
		}
	})

	t.Run("newer database is refused untouched", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.db")
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql", "0002_extra.sql")))
		writer := openAt(t, path, nil)
		if err := writer.Close(); err != nil {
			t.Fatalf("close writer: %v", err)
		}

		// A binary that only knows v1 must refuse the v2 database.
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql")))
		old, err := Open(path)
		if err == nil {
			old.Close()
			t.Fatal("open succeeded on newer database, want ErrNewerSchema")
		}
		if !errors.Is(err, ErrNewerSchema) {
			t.Fatalf("error %v is not ErrNewerSchema", err)
		}
		for _, want := range []string{version.Version, "upgrade the binary"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q must mention %q", err, want)
			}
		}
		if got := backupsOf(t, path); len(got) != 0 {
			t.Fatalf("refused open must not snapshot, got %v", got)
		}

		// The database is untouched: the current binary reopens it and finds
		// the v2 state exactly as the newer binary left it.
		swapMigrationsFS(t, mapFS(scripts("0001_base.sql", "0002_extra.sql")))
		inspected := openAt(t, path, nil)
		defer inspected.Close()
		if got := mustVersion(t, inspected); got != 2 {
			t.Fatalf("Version() after refused open = %d, want 2 (db must not be modified)", got)
		}
		if got := mustCount(t, inspected, `SELECT COUNT(*) FROM migrations`); got != 2 {
			t.Fatalf("migrations rows = %d, want 2 (refused open must not write)", got)
		}
		if got := mustCount(t, inspected, `SELECT COUNT(*) FROM base WHERE extra = 'two'`); got != 1 {
			t.Fatalf("v2 data changed by the refused open: %d rows", got)
		}
	})
}

func TestSingleOwnerLock(t *testing.T) {
	t.Run("second open on the same file fails fast with ErrDatabaseLocked", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.db")
		owner := openAt(t, path, nil)
		lockSidecar := lockPath(path)
		assertFileMode(t, lockSidecar, 0o600)

		second, err := Open(path)
		if err == nil {
			second.Close()
			t.Fatal("second open succeeded while owner holds the lock")
		}
		if !errors.Is(err, ErrDatabaseLocked) {
			t.Fatalf("error %v is not ErrDatabaseLocked", err)
		}
		if !strings.Contains(err.Error(), "database in use by another letsreview process") {
			t.Fatalf("error %q must describe the single-owner conflict", err)
		}
		if !strings.Contains(err.Error(), fmt.Sprint(os.Getpid())) {
			t.Fatalf("error %q must name the owning pid %d", err, os.Getpid())
		}
		if !strings.Contains(err.Error(), "letsreview -a") {
			t.Fatalf("error %q must point at the join flow", err)
		}

		// The owner keeps working; the refused open changed nothing.
		if got := mustVersion(t, owner); got != 2 {
			t.Fatalf("owner Version() = %d, want 2 (shipped v2 ensure applies)", got)
		}
		if err := owner.Close(); err != nil {
			t.Fatalf("owner close: %v", err)
		}

		after, err := Open(path)
		if err != nil {
			t.Fatalf("open after owner released: %v", err)
		}
		defer after.Close()
		if got := mustVersion(t, after); got != 2 {
			t.Fatalf("Version() after release = %d, want 2", got)
		}
	})

	t.Run("a different file is unaffected", func(t *testing.T) {
		dir := t.TempDir()
		first := openAt(t, filepath.Join(dir, "one.db"), nil)
		defer first.Close()
		second := openAt(t, filepath.Join(dir, "two.db"), nil)
		defer second.Close()
		if got := mustVersion(t, second); got != 2 {
			t.Fatalf("second store Version() = %d, want 2", got)
		}
	})

	t.Run("in-memory opens are never locked", func(t *testing.T) {
		first := openAt(t, ":memory:", nil)
		defer first.Close()
		second := openAt(t, ":memory:", nil)
		defer second.Close()
		// Shared-cache in-memory: both handles see the same database.
		if _, err := second.Exec(`CREATE TABLE probe (v INTEGER)`); err != nil {
			t.Fatalf("second in-memory open could not write: %v", err)
		}
		if !tableExists(t, first, "probe") {
			t.Fatal("in-memory handles must share the one database")
		}
	})
}
