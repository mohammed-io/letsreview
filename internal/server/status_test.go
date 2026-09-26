package server

// GET /api/status — the combined summary behind `letsreview status`. The
// seeds are the sweep fixtures: a project with three branch/run/session/
// comment cascades, one of whose branch refs is already deleted (the boot
// sweep removes that row before the request lands).

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mohammed-io/letsreview/internal/version"
)

func TestAPIStatusSummarizesEveryProject(t *testing.T) {
	repo := makeSweepRepo(t)
	dbPath := filepath.Join(t.TempDir(), "status.db")

	app := newTestServer(t, repo, WithDBPath(dbPath))
	seedSweepBranch(t, app.store.db, repo, "done")
	seedSweepBranch(t, app.store.db, repo, "feature")
	seedSweepBranch(t, app.store.db, repo, "gone")
	if err := app.Close(); err != nil {
		t.Fatalf("close first server: %v", err)
	}

	// done and feature keep their refs (the boot sweep must keep them);
	// gone stays refless so the boot sweep cascades it away.
	run(t, repo, "git", "branch", "done")
	run(t, repo, "git", "branch", "feature")

	// Reopen the way an owning server would: the boot sweep deletes the
	// 'gone' branch (its ref is missing) and cascades its run/session rows.
	booted := newTestServer(t, repo, WithDBPath(dbPath))
	t.Cleanup(func() { booted.Close() })

	srv := httptest.NewServer(booted.Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/status = %d, want 200", resp.StatusCode)
	}
	var got statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}

	if got.Version != version.Version {
		t.Fatalf("version = %q, want %q", got.Version, version.Version)
	}
	if len(got.Projects) != 1 {
		t.Fatalf("projects = %d, want 1 (%+v)", len(got.Projects), got.Projects)
	}
	p := got.Projects[0]
	if p.Path != repo {
		t.Fatalf("project path = %q, want %q", p.Path, repo)
	}
	if p.State != "active" {
		t.Fatalf("project state = %q, want active", p.State)
	}
	var names []string
	for _, b := range p.Branches {
		names = append(names, b.Name)
	}
	// 'main' comes from the server registering the repo's current branch;
	// 'gone' must be swept by boot.
	if !reflect.DeepEqual(names, []string{"done", "feature", "main"}) {
		t.Fatalf("branches = %v, want [done feature main]", names)
	}
	if p.LatestRun == nil {
		t.Fatal("latestRun missing: the seeds left terminal run rows")
	}
	if p.LatestRun.State != "successful" {
		t.Fatalf("latest run state = %q, want successful", p.LatestRun.State)
	}
	if p.LatestRun.RunID != "sweep-run-feature" {
		// Same-second created_at falls back to the rowid tiebreak; the
		// swept gone run cascaded away, so feature (seeded second) wins.
		t.Fatalf("latest run id = %q, want sweep-run-feature", p.LatestRun.RunID)
	}
	if p.UnresolvedComments != 3 {
		t.Fatalf("unresolved comments = %d, want 3 (the swept branch's comment detaches, stays unresolved)", p.UnresolvedComments)
	}

	// The swept branch's run must not surface anywhere in the summary.
	raw, _ := json.Marshal(got)
	if bytes.Contains(raw, []byte("sweep-run-gone")) {
		t.Fatalf("summary must not include the swept run, got %s", raw)
	}
}

func TestAPIStatusFreshProjectHasEmptySections(t *testing.T) {
	repo := makeSweepRepo(t)
	app := newTestServer(t, repo) // in-memory db: fresh store, one registered project
	t.Cleanup(func() { app.Close() })

	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/status")
	if err != nil {
		t.Fatalf("GET /api/status: %v", err)
	}
	defer resp.Body.Close()
	var got statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}
	if len(got.Projects) != 1 {
		t.Fatalf("projects = %#v, want exactly the just-registered repo", got.Projects)
	}
	p := got.Projects[0]
	if p.LatestRun != nil || p.UnresolvedComments != 0 || len(p.Branches) != 1 || p.Branches[0].Name != "main" {
		// The only branch row is the repo's current branch, registered at boot.
		t.Fatalf("fresh project must have just the registered current branch and no runs/comments, got %+v", p)
	}
}
