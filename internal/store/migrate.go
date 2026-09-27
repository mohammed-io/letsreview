package store

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// embeddedMigrations ships the migration scripts from
// internal/store/migrations. The directory currently holds no scripts yet
// (schema tickets add 0001_init.sql later); the .keep file only keeps it
// embeddable.
//
//go:embed all:migrations
var embeddedMigrations embed.FS

// migrationsFS is the filesystem the runner reads migration scripts from,
// rooted so that scripts sit at the top level. It is a package variable so
// tests can inject their own FS; production code must not change it.
var migrationsFS fs.FS = mustSubFS(embeddedMigrations, "migrations")

// migrationNameRe matches migration files named <version>_<name>.sql, e.g.
// 0001_init.sql. Files not ending in .sql are ignored; .sql files not
// matching the pattern are a load error.
var migrationNameRe = regexp.MustCompile(`^([0-9]+)_[^/]+\.sql$`)

// schemaMigrations is the version table owned by the runner itself. It is
// created before any script runs. applied_at follows the package timestamp
// convention: INTEGER Unix-epoch seconds (UTC).
const schemaMigrations = `CREATE TABLE IF NOT EXISTS migrations (
  version    INTEGER PRIMARY KEY,
  name       TEXT NOT NULL UNIQUE,
  applied_at INTEGER NOT NULL DEFAULT (unixepoch())
)`

type migration struct {
	version int64
	name    string // base file name, recorded in migrations.name
	script  string
	// fn is a Go data migration run after script inside the same
	// transaction — for remaps SQL cannot express (md5 id rebuilds) and
	// idempotent column ensures (SQLite has no ADD COLUMN IF NOT EXISTS).
	// A version with only fn ships no .sql file; it is registered in
	// goMigrations below.
	fn func(tx *sql.Tx) error
	// noTxFn runs WITHOUT the transaction wrapper, on the raw connection.
	// It exists for migrations that must flip connection pragmas
	// (foreign_keys is a no-op inside a transaction) — e.g. table
	// rebuilds that alter parent keys children reference. The
	// pre-migration VACUUM INTO backup is the safety net for this window:
	// a failure aborts Open and the operator restores the backup.
	noTxFn func(db *sql.DB) error
	noTx   bool
}

// goMigrations registers the Go-only migration steps by version. Each runs
// inside its own transaction together with its migrations row, exactly like
// a SQL script. They may interleave with SQL scripts by version — apply
// order is the sorted version sequence, and the applied check skips
// whatever a database already has.
var goMigrations = map[int64]migration{
	2: {fn: ensureSchemaColumns},
	5: {noTxFn: remapProjectIdentity, noTx: true},
}

// migrate brings the database up to date. Before anything is written it
// runs the safety net (see Open): the version guard refuses a database
// written by a newer letsreview, and pending migrations on a file-backed
// database get a VACUUM INTO snapshot first. It then creates the version
// table and applies every pending script in lexical order, each inside its
// own transaction together with its migrations row (a failing script rolls
// back both its schema changes and its version row).
func (d *DB) migrate() error {
	scripts, err := loadMigrations(migrationsFS)
	if err != nil {
		return err
	}
	current, err := d.storedVersion()
	if err != nil {
		return err
	}
	if err := guardSchema(d, current, knownVersion(scripts)); err != nil {
		return err
	}
	if _, err := d.Exec(schemaMigrations); err != nil {
		return fmt.Errorf("store: create migrations table: %w", err)
	}
	applied, err := d.appliedVersions()
	if err != nil {
		return err
	}
	scripts = append(scripts, goMigrationScripts(scripts, applied)...)
	for _, m := range scripts {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if err := d.apply(m); err != nil {
			return err
		}
	}
	return nil
}

// goMigrationScripts folds the registered Go migrations into the pending
// set: every registered version not yet applied ships as its own migration
// entry (name "<version>_go"), sorted into version order alongside the SQL
// scripts.
func goMigrationScripts(scripts []migration, applied map[int64]string) []migration {
	var out []migration
	for version, m := range goMigrations {
		if m.fn == nil && m.noTxFn == nil {
			continue
		}
		if _, ok := applied[version]; ok {
			continue
		}
		entry := m
		entry.version = version
		entry.name = fmt.Sprintf("%04d_go", version)
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out
}

// storedVersion reports the on-disk MAX(migrations.version) without
// writing: 0 when the version table does not exist yet (fresh database).
// The version guard must run before Open modifies anything, so this is a
// pure read.
func (d *DB) storedVersion() (int64, error) {
	var tables int64
	err := d.DB.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'migrations'`,
	).Scan(&tables)
	if err != nil {
		return 0, fmt.Errorf("store: read migration version: %w", err)
	}
	if tables == 0 {
		return 0, nil
	}
	return d.Version()
}

// knownVersion is the newest migration version the binary ships — SQL
// scripts plus registered Go migrations; 0 when neither has entries. The
// version guard compares against this, so Go-only steps must count.
func knownVersion(scripts []migration) int64 {
	var known int64
	for _, m := range scripts {
		if m.version > known {
			known = m.version
		}
	}
	for v := range goMigrations {
		if v > known {
			known = v
		}
	}
	return known
}

// Version returns the highest applied migration version, or 0 when none have
// been applied.
func (d *DB) Version() (int64, error) {
	var version int64
	err := d.DB.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM migrations`).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("store: read migration version: %w", err)
	}
	return version, nil
}

func (d *DB) appliedVersions() (map[int64]string, error) {
	rows, err := d.DB.Query(`SELECT version, name FROM migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: read applied migrations: %w", err)
	}
	defer rows.Close()
	applied := make(map[int64]string)
	for rows.Next() {
		var version int64
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			return nil, fmt.Errorf("store: read applied migrations: %w", err)
		}
		applied[version] = name
	}
	return applied, rows.Err()
}

// apply runs one migration script and records its version inside a single
// transaction. Scripts must not contain their own transaction control;
// statements run sequentially on the transaction's connection.
func (d *DB) apply(m migration) error {
	if m.noTx {
		// Deliberately outside any transaction: this migration type must
		// flip connection pragmas (foreign_keys is a no-op in-tx). The
		// VACUUM INTO backup taken before pending migrations is the
		// safety net; a failure here fails Open with the backup on disk.
		if m.script != "" {
			if _, err := d.Exec(m.script); err != nil {
				return fmt.Errorf("store: apply migration %s: %w", m.name, err)
			}
		}
		if m.noTxFn != nil {
			if err := m.noTxFn(d.DB); err != nil {
				return fmt.Errorf("store: apply migration %s: %w", m.name, err)
			}
		}
		if _, err := d.Exec(`INSERT INTO migrations (version, name) VALUES (?, ?)`, m.version, m.name); err != nil {
			return fmt.Errorf("store: record migration %s: %w", m.name, err)
		}
		return nil
	}
	tx, err := d.Begin()
	if err != nil {
		return fmt.Errorf("store: begin migration %s: %w", m.name, err)
	}
	defer tx.Rollback() // no-op after Commit

	if m.script != "" {
		if _, err := tx.Exec(m.script); err != nil {
			return fmt.Errorf("store: apply migration %s: %w", m.name, err)
		}
	}
	if m.fn != nil {
		if err := m.fn(tx); err != nil {
			return fmt.Errorf("store: apply migration %s: %w", m.name, err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO migrations (version, name) VALUES (?, ?)`, m.version, m.name); err != nil {
		return fmt.Errorf("store: record migration %s: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit migration %s: %w", m.name, err)
	}
	return nil
}

// loadMigrations reads every *.sql script from fsys in lexical order (the
// order fs.ReadDir guarantees, which equals numeric order for the zero-padded
// version prefix this package requires).
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("store: read migrations: %w", err)
	}
	var out []migration
	seen := make(map[int64]string)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		match := migrationNameRe.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("store: migration file %q must be named <version>_<name>.sql", name)
		}
		version, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("store: migration file %q: %w", name, err)
		}
		if prev, dup := seen[version]; dup {
			return nil, fmt.Errorf("store: duplicate migration version %d (%s, %s)", version, prev, name)
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %s: %w", name, err)
		}
		seen[version] = name
		out = append(out, migration{version: version, name: name, script: string(data)})
	}
	return out, nil
}

func mustSubFS(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		// Only possible if the embedded directory is missing, i.e. a build
		// error; panicking during package init is the honest signal.
		panic("store: embed migrations: " + err.Error())
	}
	return sub
}
