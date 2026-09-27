package server

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mohammed-io/letsreview/internal/store"
)

// scope returns the project-scoped API prefix for the server's single
// project, so tests read like the UI's project-scoped calls.
func scope(t *testing.T, app *Server) string {
	t.Helper()
	return "/api/projects/" + onlyProjectID(t, app)
}

// newTestServer builds a server on its own file-backed database: every
// :memory: open inside one process shares a single shared-cache database,
// so tests need real files (in the test's temp dir) for isolation.
func newTestServer(t *testing.T, repo string, opts ...Option) *Server {
	t.Helper()
	opts = append([]Option{WithDBPath(filepath.Join(t.TempDir(), "test.db"))}, opts...)
	app, err := New(repo, opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { app.Close() })
	return app
}

func TestWebUIIncludesReviewCockpit(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / returned %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// The server serves the built React SPA when dist/index.html exists and
	// the embedded placeholder shell otherwise; both identify as letsreview.
	spa := strings.Contains(body, `id="root"`)
	placeholder := strings.Contains(body, "make web-build")
	if !spa && !placeholder {
		t.Fatalf("expected SPA shell or placeholder shell in web UI")
	}

	// The offline demo stack ships in the binary for UI preview.
	demo := httptest.NewRequest(http.MethodGet, "/demo.json", nil)
	drec := httptest.NewRecorder()
	app.Handler().ServeHTTP(drec, demo)
	if drec.Code != http.StatusOK {
		t.Fatalf("expected demo stack to be served, got %d", drec.Code)
	}
}

func TestSessionFeedbackAndAgentPayload(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	if session.ID == "" {
		t.Fatal("expected session id")
	}
	if session.Stats["files"] != 1 || session.Stats["additions"] == 0 {
		t.Fatalf("expected changed file stats, got %#v", session.Stats)
	}

	feedback := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   2,
		"body":      "Rename this for clarity.",
	})
	if feedback.Body != "Rename this for clarity." {
		t.Fatalf("expected feedback body, got %q", feedback.Body)
	}

	payload := getJSON[map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/agent-payload")
	if _, ok := payload["repoPath"]; ok {
		t.Fatalf("expected compact payload without repo path, got %#v", payload)
	}
	if _, ok := payload["session"]; ok {
		t.Fatalf("expected compact payload without session diff data, got %#v", payload)
	}
	if _, ok := payload["directive"]; ok {
		t.Fatalf("expected compact payload without directive, got %#v", payload)
	}
	comments, ok := payload["comments"].([]any)
	if !ok {
		t.Fatalf("expected comments array in payload, got %#v", payload["comments"])
	}
	if len(comments) != 1 {
		t.Fatalf("expected one exported comment, got %#v", comments)
	}
	comment, ok := comments[0].(map[string]any)
	if !ok {
		t.Fatalf("expected exported comment object, got %#v", comments[0])
	}
	if comment["filePath"] != "main.go" || comment["body"] != "Rename this for clarity." {
		t.Fatalf("expected comment body and file path only, got %#v", comment)
	}
	if comment["startLine"] != float64(1) || comment["endLine"] != float64(2) {
		t.Fatalf("expected comment line range, got %#v", comment)
	}
	if comment["id"] == nil || comment["id"] == "" {
		t.Fatalf("expected exported comment to include id for agent resolve, got %#v", comment)
	}
	if comment["resolved"] != false {
		t.Fatalf("expected exported comment to include resolved=false, got %v", comment["resolved"])
	}
	if _, ok := comment["sessionId"]; ok {
		t.Fatalf("expected exported comment without session id, got %#v", comment)
	}
}

func TestDeleteFeedbackRemovesCommentFromAgentPayload(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	feedback := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 3,
		"endLine":   3,
		"body":      "Remove this comment.",
	})

	req := httptest.NewRequest(http.MethodDelete, scope(t, app)+"/sessions/"+session.ID+"/feedback/"+feedback.ID, nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE feedback returned %d: %s", rec.Code, rec.Body.String())
	}

	payload := getJSON[map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/agent-payload")
	comments, ok := payload["comments"].([]any)
	if !ok {
		t.Fatalf("expected comments array in payload, got %#v", payload["comments"])
	}
	if len(comments) != 0 {
		t.Fatalf("expected deleted comment to be removed, got %#v", comments)
	}
}

func TestDeleteSessionRemovesFeedbackAndSession(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   1,
		"body":      "Clear me.",
	})

	req := httptest.NewRequest(http.MethodDelete, scope(t, app)+"/sessions/"+session.ID, nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE session returned %d: %s", rec.Code, rec.Body.String())
	}

	sessions := getJSON[[]Session](t, app.Handler(), scope(t, app)+"/sessions")
	if len(sessions) != 0 {
		t.Fatalf("expected deleted session to be removed, got %#v", sessions)
	}
}

func TestSubmitReviewStoresComments(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
		"body":      "Fix this.",
	})
	postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "other.go",
		"startLine": 10,
		"endLine":   10,
		"body":      "Also this.",
	})

	submitReq := httptest.NewRequest(http.MethodPost, scope(t, app)+"/sessions/"+session.ID+"/submit-review", nil)
	submitRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(submitRec, submitReq)
	if submitRec.Code != http.StatusOK {
		t.Fatalf("POST submit-review returned %d: %s", submitRec.Code, submitRec.Body.String())
	}

	var submitResult map[string]any
	if err := json.NewDecoder(submitRec.Body).Decode(&submitResult); err != nil {
		t.Fatalf("decode submit result: %v", err)
	}
	if submitResult["status"] != "submitted" {
		t.Fatalf("expected submitted, got %v", submitResult["status"])
	}
	if submitResult["commentCount"] != float64(2) {
		t.Fatalf("expected 2 comments, got %v", submitResult["commentCount"])
	}

	events := app.Store().GetEventsAfter(session.ID, 0)
	if len(events) == 0 {
		t.Fatal("expected at least 1 event after submit")
	}
	found := false
	for _, e := range events {
		if e.Type == "review_submitted" && e.Review != nil {
			found = true
			if len(e.Review.Comments) != 2 {
				t.Fatalf("expected 2 review comments, got %d", len(e.Review.Comments))
			}
			if e.Review.Comments[0].Body != "Fix this." {
				t.Fatalf("expected first comment body, got %q", e.Review.Comments[0].Body)
			}
		}
	}
	if !found {
		t.Fatal("expected review_submitted event with review")
	}
}

func TestProjectRegistrationUsesPathPlusBranchIDAndReusesDuplicates(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	first := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repo})
	second := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repo})
	expected := mustProjectID(t, repo) // md5(path + NUL + current branch)

	if first.ID != expected {
		t.Fatalf("expected path+branch project id %q, got %q", expected, first.ID)
	}
	if second.ID != first.ID {
		t.Fatalf("expected duplicate repo registration to reuse project id, got %q and %q", first.ID, second.ID)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/projects/"+first.ID+"/heartbeat", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("heartbeat returned %d: %s", rec.Code, rec.Body.String())
	}
}

// TestProjectIdentityFollowsBranch pins the QALAMIO-50 semantics: the same
// repo checked out on another branch registers a DISTINCT project, and
// switching back reuses the first branch's project.
func TestProjectIdentityFollowsBranch(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)
	idOnDefault := mustProjectID(t, repo)

	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v", args, out)
		}
	}
	git("checkout", "-q", "-b", "feature")

	registered := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repo})
	idOnFeature := mustProjectID(t, repo)
	if registered.ID != idOnFeature {
		t.Fatalf("expected feature-branch project id %q, got %q", idOnFeature, registered.ID)
	}
	if idOnFeature == idOnDefault {
		t.Fatal("a branch switch must produce a distinct project")
	}

	projects := getJSON[[]Project](t, app.Handler(), "/api/projects")
	if len(projects) != 2 {
		t.Fatalf("expected two branch projects, got %d", len(projects))
	}

	git("checkout", "-q", "-")
	again := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repo})
	if again.ID != idOnDefault {
		t.Fatalf("switching back must reuse the original project id, got %q want %q", again.ID, idOnDefault)
	}
}

func TestListProjectsOldestFirst(t *testing.T) {
	repoA := makeRepo(t)
	repoB := makeRepo(t)
	app := newTestServer(t, repoA)

	projectB := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repoB})

	projects := getJSON[[]Project](t, app.Handler(), "/api/projects")
	if len(projects) != 2 {
		t.Fatalf("expected 2 projects, got %d", len(projects))
	}
	if projects[0].RepoPath != repoA || projects[1].ID != projectB.ID {
		t.Fatalf("expected oldest-first [A,B], got [%s %s]", projects[0].RepoPath, projects[1].RepoPath)
	}
	if projects[0].LastPing.IsZero() {
		t.Fatalf("expected lastPing to be set, got %#v", projects[0])
	}
}

func TestRemoveProjectDropsStateAndIsIdempotent(t *testing.T) {
	repoA := makeRepo(t)
	repoB := makeRepo(t)
	app := newTestServer(t, repoA)

	projectB := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repoB})
	postJSON[Session](t, app.Handler(), "/api/projects/"+projectB.ID+"/sessions", map[string]string{"mode": "working"})

	del := httptest.NewRequest(http.MethodDelete, "/api/projects/"+projectB.ID, nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, del)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE project returned %d: %s", rec.Code, rec.Body.String())
	}

	// Its scoped API surface is gone; the other project is untouched.
	sessions := httptest.NewRequest(http.MethodGet, "/api/projects/"+projectB.ID+"/sessions", nil)
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, sessions)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after removal, got %d", rec.Code)
	}
	remaining := getJSON[[]Project](t, app.Handler(), "/api/projects")
	if len(remaining) != 1 || remaining[0].RepoPath != repoA {
		t.Fatalf("expected only repo A to remain, got %#v", remaining)
	}

	// Deleting again is a plain 404, not an error.
	rec = httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/projects/"+projectB.ID, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown project, got %d", rec.Code)
	}
}

// TestUnknownAPIPathReturnsJSON verifies unmatched /api/ paths 404 as JSON
// instead of booting the SPA — otherwise the app loads at an API URL and
// every hash navigation carries a stale /api/projects/<id>/ prefix.
func TestUnknownAPIPathReturnsJSON(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	for _, path := range []string{"/api/unknown", "/api/projects/doesnotexist", "/api/projects/doesnotexist/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: expected 404, got %d", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); strings.Contains(ct, "text/html") {
			t.Fatalf("GET %s: expected JSON error, got HTML (%s)", path, ct)
		}
	}
}

func TestHealthReportsStatusOnly(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	var body map[string]string
	raw := getJSONRaw(t, app.Handler(), "/api/health")
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if len(body) != 1 || body["status"] != "ok" {
		t.Fatalf("expected health to report status only, got %#v", body)
	}
}

func TestPruneStaleMarksOnlyStaleUnpinned(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	now := time.Now().UTC()

	// fresh: the owner project New() just registered.
	freshID := onlyProjectID(t, app)

	// stale but pinned: survives (MCP-owned projects never expire).
	pinnedID, _, err := app.store.db.UpsertProject("/tmp/letsreview-test-pinned", "main", store.ProjectPinned)
	if err != nil {
		t.Fatalf("seed pinned project: %v", err)
	}
	// stale and unpinned: marked stale by the reaper.
	staleID, _, err := app.store.db.UpsertProject("/tmp/letsreview-test-stale", "main", store.ProjectActive)
	if err != nil {
		t.Fatalf("seed stale project: %v", err)
	}
	old := now.Add(-time.Hour).Unix()
	for _, id := range []string{pinnedID, staleID} {
		if _, err := app.store.db.Exec(`UPDATE projects SET last_ping = ? WHERE id = ?`, old, id); err != nil {
			t.Fatalf("backdate last_ping for %s: %v", id, err)
		}
	}

	removed := app.pruneStale(now)
	if len(removed) != 1 || removed[0] != staleID {
		t.Fatalf("expected only the stale project marked stale, got %v", removed)
	}
	for _, tc := range []struct {
		id   string
		want string
	}{{freshID, store.ProjectActive}, {pinnedID, store.ProjectPinned}, {staleID, store.ProjectStale}} {
		row, err := app.store.db.GetProject(tc.id)
		if err != nil {
			t.Fatalf("get project %s: %v", tc.id, err)
		}
		if row.State != tc.want {
			t.Fatalf("expected project %s state %q, got %q", tc.id, tc.want, row.State)
		}
	}

	// Stale rows leave the live list: the UI sees exactly the pre-SQLite
	// behavior (stale projects vanish from /api/projects).
	live := getJSON[[]Project](t, app.Handler(), "/api/projects")
	if len(live) != 2 {
		t.Fatalf("expected 2 live projects after pruning, got %d", len(live))
	}
}

func TestProjectScopedSessionsCanUseMultipleRepos(t *testing.T) {
	repoA := makeRepo(t)
	repoB := makeRepo(t)
	app := newTestServer(t, repoA)

	projectB := postJSON[Project](t, app.Handler(), "/api/projects", map[string]string{"repoPath": repoB})
	sessionB := postJSON[Session](t, app.Handler(), "/api/projects/"+projectB.ID+"/sessions", map[string]string{"mode": "working"})
	if sessionB.Meta["repo"] != filepath.Base(repoB) {
		t.Fatalf("expected scoped session to use repo B, got %#v", sessionB.Meta)
	}

	liveB := getJSON[map[string]any](t, app.Handler(), "/api/projects/"+projectB.ID+"/live")
	metaB, ok := liveB["meta"].(map[string]any)
	if !ok {
		t.Fatalf("expected project B live metadata, got %#v", liveB["meta"])
	}
	if metaB["projectID"] != projectB.ID || metaB["repo"] != filepath.Base(repoB) {
		t.Fatalf("expected project B live response, got %#v", metaB)
	}

	// The owning repo keeps its own scoped live response.
	liveA := getJSON[map[string]any](t, app.Handler(), "/api/projects/"+onlyProjectIDForRepo(t, app, repoA)+"/live")
	metaA, ok := liveA["meta"].(map[string]any)
	if !ok {
		t.Fatalf("expected project A live metadata, got %#v", liveA["meta"])
	}
	if metaA["repo"] != filepath.Base(repoA) {
		t.Fatalf("expected scoped route to use repo A, got %#v", metaA)
	}
}

func TestLiveDiffExposesRepoNameForUI(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	body := getJSON[map[string]any](t, app.Handler(), scope(t, app)+"/live")
	meta, ok := body["meta"].(map[string]any)
	if !ok {
		t.Fatalf("expected live diff metadata, got %#v", body["meta"])
	}
	if meta["repo"] != filepath.Base(repo) {
		t.Fatalf("expected repo label %q, got %#v", filepath.Base(repo), meta["repo"])
	}
	if body["summary"] == "" {
		t.Fatalf("expected live summary for UI, got %#v", body["summary"])
	}
}

func TestLiveDiffAcceptsContextLineQuery(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	req := httptest.NewRequest(http.MethodGet, scope(t, app)+"/live?contextLines=20", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET live diff returned %d: %s", rec.Code, rec.Body.String())
	}
}

func md5Hex(value string) string {
	sum := md5.Sum([]byte(value))
	return hex.EncodeToString(sum[:])
}

func TestWebUIStaticAssetsResolve(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / returned %d: %s", rec.Code, rec.Body.String())
	}
	body, err := io.ReadAll(rec.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	html := string(body)

	// Every script/stylesheet the served shell references must resolve. The
	// placeholder shell (pre-build) references no assets and is asserted by
	// its marker instead.
	if !strings.Contains(html, "make web-build") {
		re := regexp.MustCompile(`(?:src|href)="(/[^"/][^"]*)"`)
		matches := re.FindAllStringSubmatch(html, -1)
		if len(matches) == 0 {
			t.Fatalf("expected static UI to reference at least one asset")
		}
		for _, match := range matches {
			assetReq := httptest.NewRequest(http.MethodGet, match[1], nil)
			assetRec := httptest.NewRecorder()
			app.Handler().ServeHTTP(assetRec, assetReq)
			if assetRec.Code != http.StatusOK {
				t.Fatalf("asset %s returned %d", match[1], assetRec.Code)
			}
		}
	}

	// In SPA mode only the bundle reference is asserted; the placeholder shell
	// (pre-build) is asserted above.
	spaMode := strings.Contains(html, "/assets/index-")
	if !spaMode && !strings.Contains(html, "letsreview") {
		t.Fatalf("expected placeholder shell to identify as letsreview")
	}
}

func TestWebUIRootServesStaticFilesFromDisk(t *testing.T) {
	repo := makeRepo(t)
	webRoot := t.TempDir()
	t.Setenv("WEB_UI_ROOT", webRoot)
	if err := os.WriteFile(filepath.Join(webRoot, "index.html"), []byte("dev static root"), 0o644); err != nil {
		t.Fatalf("write dev index: %v", err)
	}

	app := newTestServer(t, repo)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / returned %d: %s", rec.Code, rec.Body.String())
	}
	if strings.TrimSpace(rec.Body.String()) != "dev static root" {
		t.Fatalf("expected WEB_UI_ROOT asset, got %q", rec.Body.String())
	}
}

func TestCreateSessionRejectsPlainDirectoryWithoutInitializingGit(t *testing.T) {
	dir := t.TempDir()
	app := newTestServer(t, dir)

	req := httptest.NewRequest(http.MethodPost, scope(t, app)+"/sessions", bytes.NewReader([]byte(`{"mode":"working"}`)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected bad request for non-git directory, got %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("expected no .git directory to be created, stat error: %v", err)
	}
}

func TestResolveFeedbackMarksCommentAndExcludesFromSubmit(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	fb1 := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
		"body":      "Fix this.",
	})
	fb2 := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "other.go",
		"startLine": 10,
		"endLine":   10,
		"body":      "Keep this.",
	})

	_ = fb2

	req := httptest.NewRequest(http.MethodPatch, scope(t, app)+"/sessions/"+session.ID+"/feedback/"+fb1.ID+"/resolve", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH resolve returned %d: %s", rec.Code, rec.Body.String())
	}

	sessions := getJSON[[]Session](t, app.Handler(), scope(t, app)+"/sessions")
	if len(sessions) != 1 {
		t.Fatal("expected one session")
	}
	var found Feedback
	for _, fb := range sessions[0].Feedback {
		if fb.ID == fb1.ID {
			found = fb
		}
	}
	if !found.Resolved {
		t.Fatal("expected resolved=true after PATCH")
	}
	if found.ResolvedAt == nil {
		t.Fatal("expected resolvedAt to be set")
	}

	submitReq := httptest.NewRequest(http.MethodPost, scope(t, app)+"/sessions/"+session.ID+"/submit-review", nil)
	submitRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(submitRec, submitReq)
	if submitRec.Code != http.StatusOK {
		t.Fatalf("submit returned %d: %s", submitRec.Code, submitRec.Body.String())
	}

	events := app.Store().GetEventsAfter(session.ID, 0)
	var review *SubmittedReview
	for _, e := range events {
		if e.Type == "review_submitted" && e.Review != nil {
			review = e.Review
		}
	}
	if review == nil {
		t.Fatal("expected review_submitted event")
	}
	if len(review.Comments) != 1 {
		t.Fatalf("expected 1 unresolved comment in review, got %d", len(review.Comments))
	}
	if review.Comments[0].Body != "Keep this." {
		t.Fatalf("expected unresolved comment body, got %q", review.Comments[0].Body)
	}
}

func TestResolveNonexistentFeedbackReturns404(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	req := httptest.NewRequest(http.MethodPatch, scope(t, app)+"/sessions/"+session.ID+"/feedback/fake123/resolve", nil)
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nonexistent feedback, got %d", rec.Code)
	}
}

func TestAgentPayloadIncludesResolvedStatus(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	fb := postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   1,
		"body":      "Will be resolved.",
	})

	resolveReq := httptest.NewRequest(http.MethodPatch, scope(t, app)+"/sessions/"+session.ID+"/feedback/"+fb.ID+"/resolve", nil)
	resolveRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(resolveRec, resolveReq)

	payload := getJSON[map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/agent-payload")
	comments := payload["comments"].([]any)
	if len(comments) != 1 {
		t.Fatalf("expected 1 comment, got %d", len(comments))
	}
	c := comments[0].(map[string]any)
	if c["resolved"] != true {
		t.Fatalf("expected resolved=true in agent payload, got %v", c["resolved"])
	}
}

func TestExplainCreatesRequestAndAgentResponds(t *testing.T) {
	repo := makeRepo(t)
	app := newTestServer(t, repo)

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})

	explainResult := postJSON[map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explain", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
	})
	if explainResult["summary"] == "" {
		t.Fatal("expected local explanation summary")
	}
	reqData, ok := explainResult["request"].(map[string]any)
	if !ok || reqData["id"] == "" {
		t.Fatalf("expected explanation request with id, got %v", explainResult["request"])
	}

	requests := getJSON[[]map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explanation-requests")
	if len(requests) != 1 {
		t.Fatalf("expected 1 explanation request, got %d", len(requests))
	}
	if requests[0]["resolved"] != false {
		t.Fatal("expected request to be unresolved")
	}

	explanations := getJSON[[]map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explanations")
	if len(explanations) != 0 {
		t.Fatalf("expected 0 explanations before agent responds, got %d", len(explanations))
	}

	agentExplanation := postJSON[map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explanations", map[string]any{
		"filePath":  "main.go",
		"startLine": 1,
		"endLine":   3,
		"body":      "This function returns an integer value.",
	})
	if agentExplanation["body"] != "This function returns an integer value." {
		t.Fatalf("expected explanation body, got %v", agentExplanation["body"])
	}

	explanations = getJSON[[]map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explanations")
	if len(explanations) != 1 {
		t.Fatalf("expected 1 explanation after agent responds, got %d", len(explanations))
	}
	if explanations[0]["body"] != "This function returns an integer value." {
		t.Fatalf("expected agent explanation body, got %v", explanations[0]["body"])
	}

	requests = getJSON[[]map[string]any](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/explanation-requests")
	if requests[0]["resolved"] != true {
		t.Fatal("expected request to be resolved after explanation submitted")
	}
}

func makeRepo(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	run(t, dir, "git", "init")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	run(t, dir, "git", "config", "user.name", "Test User")
	run(t, dir, "git", "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 1 }\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	run(t, dir, "git", "add", "main.go")
	run(t, dir, "git", "commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc value() int { return 2 }\nfunc added() bool { return true }\n"), 0o644); err != nil {
		t.Fatalf("write changed file: %v", err)
	}
	return dir
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()

	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, output)
	}
}

func postJSON[T any](t *testing.T, handler http.Handler, path string, body any) T {
	t.Helper()

	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("POST %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	var value T
	if err := json.NewDecoder(rec.Body).Decode(&value); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return value
}

func getJSON[T any](t *testing.T, handler http.Handler, path string) T {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	var value T
	if err := json.NewDecoder(rec.Body).Decode(&value); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return value
}

func getJSONRaw(t *testing.T, handler http.Handler, path string) []byte {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.Bytes()
}

func TestSubmitReviewDeliversToSinks(t *testing.T) {
	repo := makeRepo(t)

	var delivered []SubmittedReview
	recording := sinkFunc(func(_ context.Context, projectID string, review SubmittedReview) error {
		delivered = append(delivered, review)
		return nil
	})
	failing := sinkFunc(func(_ context.Context, _ string, _ SubmittedReview) error {
		return errors.New("github not implemented")
	})

	app := newTestServer(t, repo, WithReviewSink(recording), WithReviewSink(failing))

	session := postJSON[Session](t, app.Handler(), scope(t, app)+"/sessions", map[string]string{"mode": "working"})
	postJSON[Feedback](t, app.Handler(), scope(t, app)+"/sessions/"+session.ID+"/feedback", map[string]any{
		"filePath":  "main.go",
		"startLine": 2,
		"endLine":   2,
		"body":      "Ship it.",
	})

	submitReq := httptest.NewRequest(http.MethodPost, scope(t, app)+"/sessions/"+session.ID+"/submit-review", nil)
	submitRec := httptest.NewRecorder()
	app.Handler().ServeHTTP(submitRec, submitReq)
	if submitRec.Code != http.StatusOK {
		t.Fatalf("submit returned %d: %s", submitRec.Code, submitRec.Body.String())
	}

	if len(delivered) != 1 {
		t.Fatalf("expected recording sink to receive 1 review, got %d", len(delivered))
	}
	if len(delivered[0].Comments) != 1 || delivered[0].Comments[0].Body != "Ship it." {
		t.Fatalf("expected the unresolved comment in the delivered review, got %+v", delivered[0])
	}
	// The failing sink must not fail the reviewer's submit.
	if submitRec.Code != http.StatusOK {
		t.Fatalf("sink failure should not fail submit: %d", submitRec.Code)
	}
}

type sinkFunc func(ctx context.Context, projectID string, review SubmittedReview) error

func (f sinkFunc) PublishReview(ctx context.Context, projectID string, review SubmittedReview) error {
	return f(ctx, projectID, review)
}
