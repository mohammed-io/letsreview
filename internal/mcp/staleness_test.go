package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

// TestMCPStalenessPayloadsOwnServer walks one session through all three
// verdicts on the embedded (own) server and pins the get_feedback /
// get_review_result payload shape at each step: fresh → diff_changed
// (the diff moved after the review — including changes the agent itself
// applied) → superseded (a newer review started for the project).
func TestMCPStalenessPayloadsOwnServer(t *testing.T) {
	repo := makeMCPRepo(t)
	srv := newTestMCPServer(t, "127.0.0.1:0")
	sessionID, _ := startSession(t, srv, repo)
	base := srv.httpAddr()
	scope := projectScope(t, base, repo)

	comment := addFeedback(t, base, scope, sessionID)
	sendComments(t, base, scope, sessionID, comment)

	// Fresh: unchanged diff, no newer session — no stale fields, no warning.
	fresh := getFeedback(t, srv, sessionID)
	if fresh.Stale || fresh.StaleReason != "" || fresh.Warning != "" {
		t.Fatalf("expected fresh block {false, \"\", no warning}, got stale=%v reason=%q warning=%q", fresh.Stale, fresh.StaleReason, fresh.Warning)
	}
	if fresh.Staleness != "fresh" || len(fresh.Comments) != 1 || fresh.Comments[0].Status != "fresh" {
		t.Fatalf("expected fresh verdict with a fresh comment, got staleness=%q comments=%#v", fresh.Staleness, fresh.Comments)
	}

	// The applied change moves the live diff: stale with reason
	// diff_changed, the verbatim warning, and the per-comment status flips.
	moveDiff(t, repo)
	changed := getFeedback(t, srv, sessionID)
	if !changed.Stale || changed.StaleReason != "diff_changed" {
		t.Fatalf("expected stale/diff_changed after the diff moved, got stale=%v reason=%q", changed.Stale, changed.StaleReason)
	}
	if !strings.Contains(changed.Warning, "diff changed") || !strings.Contains(changed.Warning, "confirm with the user") {
		t.Fatalf("expected the relayable diff_changed warning, got %q", changed.Warning)
	}
	if changed.Staleness != "diff_changed" || changed.Comments[0].Status != "stale" {
		t.Fatalf("expected verdict and comment status to flip, got staleness=%q status=%q", changed.Staleness, changed.Comments[0].Status)
	}

	// The tool result text carries the same shape the agent reads.
	assertToolStaleness(t, srv, "get_feedback", sessionID, true, "diff_changed")

	// Submit the review: get_review_result repeats the verdict next to the
	// review payload.
	var submit struct {
		Status string `json:"status"`
	}
	postAPI(t, base, scope+"/sessions/"+sessionID+"/submit-review", nil, &submit)
	if submit.Status != "submitted" {
		t.Fatalf("expected submitted review, got %+v", submit)
	}
	reviewOut, err := srv.doGetReviewResult(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	review, ok := reviewOut.(ReviewResultPayload)
	if !ok {
		t.Fatalf("expected ReviewResultPayload, got %T", reviewOut)
	}
	if !review.Stale || review.StaleReason != "diff_changed" || !strings.Contains(review.Warning, "diff changed") {
		t.Fatalf("expected stale/diff_changed review result with warning, got stale=%v reason=%q warning=%q", review.Stale, review.StaleReason, review.Warning)
	}
	if review.SessionID != sessionID || len(review.Comments) != 1 {
		t.Fatalf("expected the review payload itself, got session=%s comments=%#v", review.SessionID, review.Comments)
	}
	assertToolStaleness(t, srv, "get_review_result", sessionID, true, "diff_changed")

	// A second review for the same project supersedes the first session's
	// payloads; the newest session stays fresh.
	secondSession, _ := startSession(t, srv, repo)
	superseded := getFeedback(t, srv, sessionID)
	if !superseded.Stale || superseded.StaleReason != "superseded" {
		t.Fatalf("expected stale/superseded after the newer review, got stale=%v reason=%q", superseded.Stale, superseded.StaleReason)
	}
	if !strings.Contains(superseded.Warning, "newer review") {
		t.Fatalf("expected the relayable superseded warning, got %q", superseded.Warning)
	}
	assertToolStaleness(t, srv, "get_feedback", sessionID, true, "superseded")

	supersededReview, err := srv.doGetReviewResult(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("get review result: %v", err)
	}
	if r := supersededReview.(ReviewResultPayload); !r.Stale || r.StaleReason != "superseded" {
		t.Fatalf("expected stale/superseded review result, got stale=%v reason=%q", r.Stale, r.StaleReason)
	}

	newest := getFeedback(t, srv, secondSession)
	if newest.Stale || newest.StaleReason != "" || newest.Staleness != "fresh" {
		t.Fatalf("expected the newest session fresh, got stale=%v reason=%q staleness=%q", newest.Stale, newest.StaleReason, newest.Staleness)
	}
}

// TestMCPStalenessPayloadsJoinedServer pins the same payload shape against
// a joined root server: the MCP layer only restates the verdict the shared
// server computes, in both modes.
func TestMCPStalenessPayloadsJoinedServer(t *testing.T) {
	repo := makeMCPRepo(t)
	base, stop := startRootServer(t, repo)
	defer stop()

	srv := newTestMCPServer(t, base)
	sessionID, _ := startSession(t, srv, repo)
	scope := projectScope(t, base, repo)

	comment := addFeedback(t, base, scope, sessionID)
	sendComments(t, base, scope, sessionID, comment)

	fresh := getFeedback(t, srv, sessionID)
	if fresh.Stale || fresh.StaleReason != "" || fresh.Warning != "" || fresh.Staleness != "fresh" {
		t.Fatalf("expected fresh payload through the joined server, got stale=%v reason=%q warning=%q staleness=%q", fresh.Stale, fresh.StaleReason, fresh.Warning, fresh.Staleness)
	}

	moveDiff(t, repo)
	changed := getFeedback(t, srv, sessionID)
	if !changed.Stale || changed.StaleReason != "diff_changed" || changed.Warning == "" {
		t.Fatalf("expected stale/diff_changed with warning through the joined server, got stale=%v reason=%q warning=%q", changed.Stale, changed.StaleReason, changed.Warning)
	}

	secondSession, _ := startSession(t, srv, repo)
	superseded := getFeedback(t, srv, sessionID)
	if !superseded.Stale || superseded.StaleReason != "superseded" || superseded.Warning == "" {
		t.Fatalf("expected stale/superseded with warning through the joined server, got stale=%v reason=%q warning=%q", superseded.Stale, superseded.StaleReason, superseded.Warning)
	}
	newest := getFeedback(t, srv, secondSession)
	if newest.Stale || newest.StaleReason != "" {
		t.Fatalf("expected the newest session fresh through the joined server, got stale=%v reason=%q", newest.Stale, newest.StaleReason)
	}
}

// moveDiff edits the fixture's tracked file so the live working-tree diff
// no longer matches any earlier session's diff hash.
func moveDiff(t *testing.T, repo string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n\nfunc value() int { return 3 }\nfunc added() bool { return true }\nfunc moved() string { return \"x\" }\n"), 0o644); err != nil {
		t.Fatalf("move diff: %v", err)
	}
}

// assertToolStaleness decodes the tool's JSON result text and pins the
// staleness keys the calling agent reads off the wire.
func assertToolStaleness(t *testing.T, srv *MCPServer, tool, sessionID string, wantStale bool, wantReason string) {
	t.Helper()
	var res *mcp.CallToolResult
	var err error
	switch tool {
	case "get_feedback":
		res, err = srv.handleGetFeedback(context.Background(), callRequest(t, tool, map[string]any{"sessionId": sessionID}))
	case "get_review_result":
		res, err = srv.handleGetReviewResult(context.Background(), callRequest(t, tool, map[string]any{"sessionId": sessionID}))
	default:
		t.Fatalf("unknown tool %q", tool)
	}
	if err != nil {
		t.Fatalf("%s handler: %v", tool, err)
	}
	var payload struct {
		Stale       bool   `json:"stale"`
		StaleReason string `json:"staleReason"`
		Warning     string `json:"warning"`
	}
	if err := json.Unmarshal([]byte(resultText(t, res)), &payload); err != nil {
		t.Fatalf("decode %s result: %v", tool, err)
	}
	if payload.Stale != wantStale || payload.StaleReason != wantReason || (wantStale && payload.Warning == "") {
		t.Fatalf("%s wire shape: expected stale=%v reason=%q with warning, got stale=%v reason=%q warning=%q", tool, wantStale, wantReason, payload.Stale, payload.StaleReason, payload.Warning)
	}
}
