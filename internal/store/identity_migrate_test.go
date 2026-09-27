package store

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestIdentityMigrationRemapsToPathPlusBranch drives migration v5 end to
// end: a v4-shaped database (md5(path) project ids, projects table without
// a branch column, UNIQUE(path)) rebuilds to path+branch identity, moves
// every child, and drops branchless projects with their history
// (QALAMIO-50).
func TestIdentityMigrationRemapsToPathPlusBranch(t *testing.T) {
	// A real repo: the boot-time branch sweep deletes branch rows whose
	// ref no longer resolves, so the seeded branch must be real.
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v", args, out)
		}
	}
	git("init", "-q", "-b", "master")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-q", "-m", "init")
	abs, err := filepath.Abs(repo)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a v4-era binary: the shipped scripts without the v5 step.
	delete(goMigrations, 5)
	dbPath := filepath.Join(t.TempDir(), "v4.db")
	seedV4IdentityDB(t, dbPath, abs, "master")
	// The v5 step ships again: the reopen must apply it.
	goMigrations[5] = migration{noTxFn: remapProjectIdentity, noTx: true}

	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen (migration v5 applies): %v", err)
	}
	defer db.Close()

	if got := mustVersion(t, db); got != 6 {
		t.Fatalf("Version() = %d, want 6 after the pending migrations (identity + pass inputs)", got)
	}

	// The live project remapped: md5(path + NUL + branch), branch recorded.
	wantID := projectIdentity(abs, "master")
	if _, err := db.GetProject(wantID); err != nil {
		t.Fatalf("remapped project missing (want %s): %v", wantID, err)
	}
	var branch string
	if err := db.QueryRow(`SELECT branch FROM projects WHERE id = ?`, wantID).Scan(&branch); err != nil || branch != "master" {
		t.Fatalf("remapped project branch = %q (%v), want master", branch, err)
	}

	// Children followed.
	var runs, sessions int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pipeline_runs WHERE project_id = ?`, wantID).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("runs remapped = %d (%v), want 1", runs, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE project_id = ?`, wantID).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions remapped = %d (%v), want 1", sessions, err)
	}

	// The branchless project dropped with its history.
	var branchless int
	if err := db.QueryRow(`SELECT COUNT(*) FROM projects WHERE path = ?`, abs+"-orphan").Scan(&branchless); err != nil || branchless != 0 {
		t.Fatalf("branchless project survived: %d (%v)", branchless, err)
	}

	// The rebuilt identity is enforced: two branches, same path, two rows.
	if _, _, err := db.UpsertProject(abs, "feature", ProjectActive); err != nil {
		t.Fatalf("second branch project: %v", err)
	}
	var two int
	if err := db.QueryRow(`SELECT COUNT(*) FROM projects WHERE path = ?`, abs).Scan(&two); err != nil || two != 2 {
		t.Fatalf("same repo on two branches = %d rows (%v), want 2", two, err)
	}
}

// seedV4IdentityDB opens the test scripts down to v4, then rewrites the
// projects table into the pre-v5 shape: md5(path) ids, no branch column,
// UNIQUE(path). One project with a branch row (plus a run and a session),
// one branchless project with a run of its own.
func seedV4IdentityDB(t *testing.T, dbPath, repoPath, branch string) {
	t.Helper()
	db, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open v4 store: %v", err)
	}
	legacy := func(path string) string {
		sum := md5.Sum([]byte(path))
		return hex.EncodeToString(sum[:])
	}

	// Rebuild projects into the v4 shape FIRST: dropping the table with
	// foreign keys on would cascade away any children seeded before it.
	for _, stmt := range []string{
		`CREATE TABLE projects_v4 (
			id         TEXT PRIMARY KEY,
			path       TEXT NOT NULL UNIQUE,
			state      TEXT NOT NULL DEFAULT 'active'
			           CHECK (state IN ('active','stale','pinned')),
			created_at INTEGER NOT NULL DEFAULT (unixepoch()),
			last_ping  INTEGER NOT NULL DEFAULT (unixepoch())
		)`,
		`INSERT INTO projects_v4 SELECT id, path, state, created_at, last_ping FROM projects`,
		`DROP TABLE projects`,
		`ALTER TABLE projects_v4 RENAME TO projects`,
		`DELETE FROM migrations WHERE version >= 5`,
		// A v4-era binary never shipped the input inspector (0006) either:
		// drop its tables so the reopen re-applies every pending step.
		`DROP TABLE IF EXISTS pipeline_pass_input_files`,
		`DROP TABLE IF EXISTS pipeline_input_blobs`,
		`DROP TABLE IF EXISTS pipeline_pass_inputs`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("rebuild v4 projects (%s): %v", stmt, err)
		}
	}

	seed := func(projectID, path string, withBranch bool) int64 {
		t.Helper()
		state := ProjectActive
		createdAt := time.Now().UTC().Unix()
		if withBranch {
			if _, err := db.Exec(`INSERT INTO projects (id, path, state, created_at, last_ping) VALUES (?, ?, ?, ?, ?)`,
				projectID, path, state, createdAt, createdAt); err != nil {
				t.Fatalf("seed project %s: %v", path, err)
			}
			var branchID int64
			if err := db.QueryRow(`INSERT INTO branches (project_id, name) VALUES (?, ?) RETURNING id`, projectID, branch).Scan(&branchID); err != nil {
				t.Fatalf("seed branch: %v", err)
			}
			if _, err := db.Exec(`INSERT INTO pipeline_runs (run_id, project_id, branch_id, state, diff_hash)
				VALUES ('run-remapped', ?, ?, 'successful', 'abc')`, projectID, branchID); err != nil {
				t.Fatalf("seed run: %v", err)
			}
			if _, err := db.Exec(`INSERT INTO sessions (id, project_id, branch_id) VALUES ('ses-1', ?, ?)`, projectID, branchID); err != nil {
				t.Fatalf("seed session: %v", err)
			}
			return branchID
		}
		if _, err := db.Exec(`INSERT INTO projects (id, path, state, created_at, last_ping) VALUES (?, ?, ?, ?, ?)`,
			projectID, path, state, createdAt, createdAt); err != nil {
			t.Fatalf("seed orphan project: %v", err)
		}
		return 0
	}
	seed(legacy(repoPath), repoPath, true)
	seed(legacy(repoPath+"-orphan"), repoPath+"-orphan", false)

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}
