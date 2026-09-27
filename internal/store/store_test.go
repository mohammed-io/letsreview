package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

// swapMigrationsFS replaces the runner's script source for the duration of
// the test. fstest.MapFS is the throwaway test-only migration set; nothing
// test-related ships in the embedded migrations FS. The registered Go
// migrations are cleared alongside: they target the shipped schema's
// tables, and the runner-mechanics tests build their own version ladders.
func swapMigrationsFS(t *testing.T, fsys fs.FS) {
	t.Helper()
	prevFS := migrationsFS
	prevGo := goMigrations
	migrationsFS = fsys
	goMigrations = nil
	t.Cleanup(func() {
		migrationsFS = prevFS
		goMigrations = prevGo
	})
}

func mapFS(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, data := range files {
		out[name] = &fstest.MapFile{Data: []byte(data)}
	}
	return out
}

// openAt opens a store at an explicit path (":memory:" passes through
// unchanged).
func openAt(t *testing.T, path string, fsys fs.FS) *DB {
	t.Helper()
	if fsys != nil {
		swapMigrationsFS(t, fsys)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// openFile opens a file-backed store at a fresh path inside t.TempDir().
func openFile(t *testing.T, fsys fs.FS, parts ...string) *DB {
	t.Helper()
	if len(parts) == 0 {
		parts = []string{"x.db"}
	}
	return openAt(t, filepath.Join(append([]string{t.TempDir()}, parts...)...), fsys)
}

func assertFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permissions not enforced on windows")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s perms = %v, want %v", path, got, want)
	}
}

func mustVersion(t *testing.T, db *DB) int64 {
	t.Helper()
	v, err := db.Version()
	if err != nil {
		t.Fatalf("Version(): %v", err)
	}
	return v
}

func mustCount(t *testing.T, db *DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

func tableExists(t *testing.T, db *DB, name string) bool {
	t.Helper()
	var n int64
	err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name,
	).Scan(&n)
	if err != nil {
		t.Fatalf("sqlite_master lookup %s: %v", name, err)
	}
	return n == 1
}

func TestOpenFreshFile(t *testing.T) {
	db := openFile(t, nil, "nested", "letsreview.db") // shipped FS: §1 schema
	path := db.Path()

	assertFileMode(t, path, 0o600)
	assertFileMode(t, filepath.Dir(path), 0o700)

	if !tableExists(t, db, "migrations") {
		t.Fatal("migrations table missing after Open")
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM migrations`); got != 6 {
		t.Fatalf("migrations rows = %d, want 6 (0001 + v2 ensure + v3 pass logs + v4 run content + v5 identity + v6 pass inputs)", got)
	}
	if got := mustVersion(t, db); got != 6 {
		t.Fatalf("Version() = %d, want 6", got)
	}
	for _, table := range []string{"projects", "branches", "pipeline_runs"} {
		if !tableExists(t, db, table) {
			t.Fatalf("table %s missing after Open", table)
		}
	}

	// WAL sidecars exist after the first write and must be as restrictive as
	// the database file.
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := path + suffix
		if _, err := os.Stat(sidecar); err == nil {
			assertFileMode(t, sidecar, 0o600)
		}
	}
}

func TestPragmasAppliedOnOpen(t *testing.T) {
	db := openFile(t, nil)

	tests := []struct {
		pragma string
		want   string
	}{
		{"journal_mode", "wal"},
		{"busy_timeout", "5000"},
		{"foreign_keys", "1"},
		{"synchronous", "1"}, // NORMAL
	}
	for _, tt := range tests {
		t.Run(tt.pragma, func(t *testing.T) {
			var got string
			if err := db.QueryRow(`PRAGMA ` + tt.pragma).Scan(&got); err != nil {
				t.Fatalf("PRAGMA %s: %v", tt.pragma, err)
			}
			if got != tt.want {
				t.Fatalf("PRAGMA %s = %q, want %q", tt.pragma, got, tt.want)
			}
		})
	}
}

func TestOpenWithScriptsRecordsVersions(t *testing.T) {
	db := openFile(t, mapFS(map[string]string{
		"0001_projects.sql": "CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT NOT NULL);",
		"0002_seed.sql":     "INSERT INTO projects (name) VALUES ('demo');",
	}))

	if got := mustVersion(t, db); got != 2 {
		t.Fatalf("Version() = %d, want 2", got)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM migrations`); got != 2 {
		t.Fatalf("migrations rows = %d, want 2", got)
	}
	var name string
	var appliedAt int64
	if err := db.QueryRow(
		`SELECT name, applied_at FROM migrations WHERE version = 1`,
	).Scan(&name, &appliedAt); err != nil {
		t.Fatalf("read migrations row: %v", err)
	}
	if name != "0001_projects.sql" {
		t.Fatalf("migrations.name = %q, want 0001_projects.sql", name)
	}
	if appliedAt <= 0 {
		t.Fatalf("applied_at = %d, want a Unix-epoch timestamp", appliedAt)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM projects`); got != 1 {
		t.Fatalf("projects rows = %d, want 1", got)
	}
}

func TestReopenIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	swapMigrationsFS(t, mapFS(map[string]string{
		"0001_t.sql": "CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (1);",
		"0002_u.sql": "INSERT INTO t VALUES (2);",
	}))

	first, err := Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	var appliedAt1 int64
	if err := first.QueryRow(
		`SELECT applied_at FROM migrations WHERE version = 1`,
	).Scan(&appliedAt1); err != nil {
		t.Fatalf("read applied_at: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}

	second, err := Open(path) // same FS: everything already applied
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer second.Close()

	if got := mustVersion(t, second); got != 2 {
		t.Fatalf("Version() after reopen = %d, want 2", got)
	}
	if got := mustCount(t, second, `SELECT COUNT(*) FROM migrations`); got != 2 {
		t.Fatalf("migrations rows after reopen = %d, want 2 (no re-apply)", got)
	}
	if got := mustCount(t, second, `SELECT COUNT(*) FROM t`); got != 2 {
		t.Fatalf("t rows after reopen = %d, want 2 (scripts must not re-run)", got)
	}
	var appliedAt2 int64
	if err := second.QueryRow(
		`SELECT applied_at FROM migrations WHERE version = 1`,
	).Scan(&appliedAt2); err != nil {
		t.Fatalf("read applied_at after reopen: %v", err)
	}
	if appliedAt1 != appliedAt2 {
		t.Fatalf("applied_at changed on reopen: %d != %d", appliedAt1, appliedAt2)
	}
}

func TestFailingMigrationRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	swapMigrationsFS(t, mapFS(map[string]string{
		"0001_ok.sql":  "CREATE TABLE keep (v INTEGER); INSERT INTO keep VALUES (7);",
		"0002_bad.sql": "CREATE TABLE ghost (v INTEGER); INSERT INTO missing_table VALUES (1);",
	}))

	db, err := Open(path)
	if err == nil {
		db.Close()
		t.Fatal("Open succeeded, want migration 0002_bad.sql to fail")
	}
	if !strings.Contains(err.Error(), "0002_bad.sql") {
		t.Fatalf("error %q does not name the failing migration", err)
	}

	// Re-open with only the good migration to inspect the rolled-back state.
	swapMigrationsFS(t, mapFS(map[string]string{"0001_ok.sql": "CREATE TABLE IF NOT EXISTS keep (v INTEGER);"}))
	db, err = Open(path)
	if err != nil {
		t.Fatalf("reopen after failure: %v", err)
	}
	defer db.Close()

	if got := mustVersion(t, db); got != 1 {
		t.Fatalf("Version() = %d, want 1 (bad migration must not record a version)", got)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM migrations`); got != 1 {
		t.Fatalf("migrations rows = %d, want 1", got)
	}
	if tableExists(t, db, "ghost") {
		t.Fatal("table created by the failed migration survived its transaction")
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM keep`); got != 1 {
		t.Fatalf("keep rows = %d, want 1 (0001 data must survive)", got)
	}

	// Shipping a fixed 0002 lets migration continue from where it stopped.
	swapMigrationsFS(t, mapFS(map[string]string{
		"0001_ok.sql":    "CREATE TABLE IF NOT EXISTS keep (v INTEGER);",
		"0002_fixed.sql": "INSERT INTO keep VALUES (8);",
	}))
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	fixed, err := Open(path)
	if err != nil {
		t.Fatalf("open with fixed 0002: %v", err)
	}
	defer fixed.Close()
	if got := mustVersion(t, fixed); got != 2 {
		t.Fatalf("Version() after fix = %d, want 2", got)
	}
	if got := mustCount(t, fixed, `SELECT COUNT(*) FROM keep`); got != 2 {
		t.Fatalf("keep rows after fix = %d, want 2", got)
	}
}

func TestMigrationsApplyInLexicalOrder(t *testing.T) {
	// Lexical order is NOT numeric order here: "10_..." sorts before "2_...".
	// The log table records insertion order via rowid.
	db := openFile(t, mapFS(map[string]string{
		"2_later.sql":  "INSERT INTO log VALUES (2);",
		"10_first.sql": "CREATE TABLE log (v INTEGER); INSERT INTO log VALUES (10);",
	}))

	var got []int64
	rows, err := db.Query(`SELECT v FROM log ORDER BY rowid`)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan log: %v", err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	want := []int64{10, 2}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("applied order = %v, want %v (lexical, not numeric)", got, want)
	}
	if got := mustVersion(t, db); got != 10 {
		t.Fatalf("Version() = %d, want 10", got)
	}
}

func TestLoadMigrationsValidation(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		wantErr string
	}{
		{
			name:  "valid set",
			files: map[string]string{"0001_a.sql": "SELECT 1;", "0002_b.sql": "SELECT 2;"},
		},
		{
			name:    "sql file without version prefix",
			files:   map[string]string{"bogus.sql": "SELECT 1;"},
			wantErr: "must be named",
		},
		{
			name:    "duplicate version",
			files:   map[string]string{"0001_a.sql": "SELECT 1;", "0001_b.sql": "SELECT 2;"},
			wantErr: "duplicate migration version 1",
		},
		{
			name:  "non-sql files ignored",
			files: map[string]string{".keep": "", "0001_a.sql": "SELECT 1;"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := loadMigrations(mapFS(tt.files))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("loadMigrations() error = %v, want contains %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadMigrations(): %v", err)
			}
			if len(got) == 0 {
				t.Fatal("loadMigrations() returned no scripts for a valid set")
			}
		})
	}
}

func TestInMemoryMode(t *testing.T) {
	db := openAt(t, ":memory:", mapFS(map[string]string{
		"0001_t.sql": "CREATE TABLE t (v INTEGER); INSERT INTO t VALUES (42);",
	}))

	if !db.InMemory() || db.Path() != ":memory:" {
		t.Fatalf("db = path %q memory %v, want :memory: + true", db.Path(), db.InMemory())
	}
	if got := mustVersion(t, db); got != 1 {
		t.Fatalf("Version() = %d, want 1 (injected FS ships only 0001_t)", got)
	}
	// Separate pool round-trips: with the shared-cache + single-conn wiring
	// every call sees the same data instead of a fresh empty memory DB.
	if got := mustCount(t, db, `SELECT COUNT(*) FROM t WHERE v = 42`); got != 1 {
		t.Fatalf("t rows = %d, want 1", got)
	}
	if _, err := db.Exec(`INSERT INTO t VALUES (43)`); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if got := mustCount(t, db, `SELECT COUNT(*) FROM t`); got != 2 {
		t.Fatalf("t rows after insert = %d, want 2", got)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := os.Stat(":memory:"); err == nil {
		t.Fatal("in-memory mode must not create a file named :memory:")
	}
}

func TestResolvePath(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "override.db")

	tests := []struct {
		name    string
		path    string
		home    string
		env     string
		want    string
		wantErr bool
	}{
		{
			name: "explicit path wins over env",
			path: dbPath, home: home, env: "/elsewhere/db", want: dbPath,
		},
		{
			name: "env beats default",
			path: "", home: home, env: dbPath, want: dbPath,
		},
		{
			name: "default under home",
			path: "", home: home, env: "", want: filepath.Join(home, ".letsreview", "letsreview.db"),
		},
		{
			name: "no path, no env, no home",
			path: "", home: "", env: "", wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", tt.home)
			t.Setenv(EnvDB, tt.env)
			got, err := resolvePath(tt.path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("resolvePath(%q) = %q, want error", tt.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolvePath(%q): %v", tt.path, err)
			}
			if got != tt.want {
				t.Fatalf("resolvePath(%q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
}

// TestEnvVarFileBacked mirrors the acceptance case
// LETSREVIEW_DB=/tmp/x.db: Open("") with the env var set must create the
// database file and the migrations table there.
func TestEnvVarFileBacked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.db")
	t.Setenv(EnvDB, path)

	db, err := Open("")
	if err != nil {
		t.Fatalf("Open(\"\") with %s: %v", EnvDB, err)
	}
	defer db.Close()

	assertFileMode(t, path, 0o600)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("env-backed database file missing: %v", err)
	}
	if !tableExists(t, db, "migrations") {
		t.Fatal("migrations table missing in env-backed database")
	}
}

// TestQueriesRunThroughEmbeddedHandle pins the contract later persistence
// tickets rely on: the embedded *sql.DB executes real queries and surfaces
// driver errors as errors.
func TestQueriesRunThroughEmbeddedHandle(t *testing.T) {
	db := openFile(t, mapFS(map[string]string{
		"0001_t.sql": "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT NOT NULL);",
	}))
	if _, err := db.Exec(`INSERT INTO t (v) VALUES ('a'), ('b')`); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT v FROM t WHERE id = 2`).Scan(&got); err != nil {
		t.Fatalf("QueryRow: %v", err)
	}
	if got != "b" {
		t.Fatalf("v = %q, want b", got)
	}
	if _, err := db.Exec(`INSERT INTO t (id) VALUES (3)`); err == nil {
		t.Fatal("NOT NULL violation must surface as an error")
	}
	if !errors.Is(sql.ErrNoRows, db.QueryRow(`SELECT v FROM t WHERE id = 99`).Scan(&got)) {
		t.Fatal("missing row must return sql.ErrNoRows")
	}
}
