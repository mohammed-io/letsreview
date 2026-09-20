# letsreview Handbook

`letsreview` is a local code-review assistant. It opens a browser UI for Git diffs, lets a human leave line feedback, then exposes submitted feedback to an AI agent through MCP.

## Mental Model

There are two binaries:

- `letsreview`: CLI + local HTTP server + embedded web UI. Subcommands: `mcp`, `stop`.
- `letsreview mcp`: same binary in stdio MCP server mode for agents.

There are two review surfaces:

- **Live**: always shows current working tree vs `HEAD`, refreshed every 2 seconds.
- **Sessions**: snapshots a chosen comparison so review comments attach to stable diff rows.

The app never initializes Git repos. It accepts a path, but diff loading expects that path to already be a Git repository. Non-Git paths fail when Live or Sessions diff data is requested.

## Build

From repo root:

```sh
go build -o letsreview .
```

During sandboxed/local dev, use writable Go cache if needed:

```sh
GOCACHE=/private/tmp/letsreview-gocache go build -o letsreview .
```

## Web UI development (React SPA)

The web UI is a vite + React (TypeScript + Tailwind) SPA under
`internal/server/web/`. It renders the change-stack review UI: overview page,
per-layer diffs with sequence diagrams, security blast radius, and a per-file
diff view.

Production build (two steps — the Go binary embeds `web/dist`):

```sh
make web-build
go build -o letsreview .
```

Until `dist/index.html` exists, the server serves a small embedded placeholder
page. Re-run `npm run build` + `go build` whenever the SPA changes.

Development (two terminals, HMR):

```sh
# terminal 1 — Go API on :55492
./letsreview /path/to/git/repo

# terminal 2 — vite dev server on :5173, proxying /api to :55492
cd internal/server/web && npm run dev
```

`LETSREVIEW_ADDR` overrides the proxy target when a second letsreview instance
runs on another port (e.g. `LETSREVIEW_ADDR=http://127.0.0.1:55599 npm run dev`).

When the API is unreachable, the SPA falls back to the bundled demo stack
(`web/public/demo.json`) so pages still render for styling work. Regenerate it
with `make demo-stack` (same Go builder the server uses; inputs are a unified
diff plus `layers-output.json` / `findings-output.json`).

## Start UI

```sh
./letsreview /path/to/git/repo
```

Default address:

```txt
127.0.0.1:55492
```

Example output:

```txt
letsreview is running at http://127.0.0.1:55492?project=89a35363ec8de7131a16c2ed7419999a
reviewing /path/to/git/repo
```

Open URL in browser. Running without arguments shows help.

## CLI Flags

```sh
letsreview <repo>
```

A repo path is required. No default is assumed.

Available flags:

```txt
-addr string
    Address to listen on. Default: 127.0.0.1:55492

-open
    Open the browser automatically. Opt-in; the default is silent
    (the URL is printed to stdout).

-layers-json string
    Layer grouping JSON (layers-output.json) from the review pipeline.
    Groups the diff into capability layers with summaries. Without it, the
    whole diff renders as a single "All changes" layer.

-findings-json string
    Findings JSON (findings-output.json) from the review pipeline. Adds
    findings, sequence diagrams and the security blast-radius graph.

-base string
    Base ref or range to review (e.g. "main...HEAD") instead of the
    working tree. Applies to the change stack and the live diff.

-generate-layers
    Before serving, generate the layer/findings JSON with the AI pipeline
    (same as `letsreview layers`) and load the results. Slow — each pass
    runs an agent; needs LAYER_BIN (default agy) on PATH.
```

### `letsreview layers`

Generates the capability-layer and findings JSON for a repo:

```sh
letsreview layers <repo> [--base main...HEAD] [-o dir] [--bin agy] [--model id]
```

- renders the repo's review diff (working tree incl. untracked files, or the
  `--base` range) to a temp file
- runs the layering pass, then the findings pass, through the configured
  agent CLI (`LAYER_BIN`/`LAYER_MODEL` env, or `--bin`/`--model`; default
  `agy` / `gemini-3.8-flash-low`)
- validates both replies against the server's JSON schemas, then writes
  `layers-output.json` + `findings-output.json` to `-o` (default
  `~/.local/share/letsreview/layers/<projectID>` — outside the repo so the
  artifacts never join their own diff)
- prints the exact `letsreview <repo> --layers-json … --findings-json …`
  command to serve the result

The agent calls send the diff to your configured AI provider — nothing is
uploaded by letsreview itself, and no generation runs unless you ask for it.

### `letsreview findings`

Reads the AI findings back for a repo from the running server:

```sh
letsreview findings <repo> [--severity critical,major] [--json] [-a addr]
```

Prints each finding as `[SEVERITY] file:line  ID — title` with detail,
status, labels and layer, ordered by severity. `--json` emits the raw array
(for agents); `--severity` filters (comma-separated).

### `letsreview comments`

Reads the human reviewer's comments from the project's latest review session:

```sh
letsreview comments <repo> [--json] [-a addr]
```

Prints each comment with its resolved state and file:line anchor — the same
unresolved set an agent receives on submit review.

Examples:

```sh
./letsreview ~/Projects/email-client
./letsreview -addr 127.0.0.1:6000 ~/Projects/email-client
./letsreview -open .
```

## Multiple Repos

First `letsreview` process starts HTTP server.

If another `letsreview` process starts with same `-addr`, it does not start a second server. It registers its repo with existing server through:

```txt
POST /api/projects
```

Then it prints a project-scoped URL:

```txt
http://127.0.0.1:55492?project=<project-id>
```

That lets multiple repos be open in same UI server.

Project IDs are MD5 hashes of absolute repo paths.

## Live Mode

The web UI always renders the current review scope (working tree vs `HEAD`, or
the `--base` range when given) as a change stack: an overview page with stat
cards and layer summaries, one page per layer with split diffs, and a security
blast-radius graph.

It calls:

```txt
GET /api/change-stack/overview            (default project)
GET /api/projects/{projectID}/change-stack/overview
GET /api/projects/{projectID}/change-stack/revision
GET /api/projects/{projectID}/change-stack/layers/{layerID}
```

Behavior:

- the overview loads once per project; per-layer diffs fetch lazily
- the UI polls the revision every 2 seconds; on change it reloads the stack
  and invalidates cached layers
- with `--layers-json`, files group into capability layers; without it, the
  whole diff renders as a single "All changes" layer
- files touched by the diff but absent from the layers JSON gather into an
  "Additional changes" layer; files listed in the JSON but no longer changed
  are dropped
- working-tree mode also reviews untracked (never `git add`ed) files as new
  files, so agent-written code is reviewable before any commit; binary files,
  gitignored paths, symlinks, files over 1 MiB, and more than 500 untracked
  files are skipped
- browser-only state (viewed files, sidebar, drafts) is in memory per tab —
  refreshing the page resets it

## Review Delivery Adapters

Submitted reviews always land in the server's in-memory session store — the
local adapter that `letsreview comments` and the MCP agent read. Additional
delivery targets plug in through the `ReviewSink` interface
(`internal/server/review_sink.go`): `GitHubReviewSink` is the reserved seam
for posting comments directly onto a GitHub pull request; until implemented
it reports a clear error instead of dropping reviews, and sink failures never
fail the reviewer's submit.

## Review Findings

With `--findings-json`, each finding (id, severity, file, line) renders
inline in the diff under the exact line it reports, styled as a reviewer-bot
comment with severity color (critical red, major orange, minor yellow,
trivial gray), labels, and status. Findings whose line is context, collapsed,
or truncated render once at the top of the file card. File headers show a
findings-count chip; the overview Summary card lists all findings and each
one links to its file inside the layer that contains it.

Without a findings JSON, findings rollups show zero and the copy explains how
to provide one.

## Sessions Mode

Sessions mode creates snapshot reviews.

Supported diff types:

- `working`: working tree vs `HEAD`
- `staged`: staged changes
- `refs`: base ref plus optional head ref; the base alone may be a range such
  as `main...HEAD` (merge-base diff)

Create session through UI or API:

```txt
POST /api/sessions
POST /api/projects/{projectID}/sessions
```

Example request:

```json
{
  "mode": "refs",
  "baseRef": "main",
  "headRef": "feature-branch"
}
```

Session diffs are snapshots. If files change later, create a new session.

## Diff Rendering

Diffs render as DOM split rows (old pane | new pane) inside file cards.

- unchanged runs longer than 8 lines collapse behind an "N unmodified lines"
  bar
- very large files truncate at 900 changed rows per file
- syntax highlighting is lightweight token coloring in the browser; it is not
  language-server semantic highlighting
- a minimap on the right edge of the layer page tracks position and marks
  changed regions

## Web UI Routes

Hash routes carry the project ID so a review URL is shareable:

```txt
#/project/<projectID>/overview
#/project/<projectID>/blast-radius
#/project/<projectID>/layers/<n>                 (files view, all files)
#/project/<projectID>/layers/<n>?view=diagrams   (sequence diagrams)
#/project/<projectID>/layers/<n>?view=files&file=<path>   (file tree + one diff)
```

Project-less forms (`#/overview`, `#/layers/1`) resolve to the default
project; the URL upgrades to the project-scoped form once the project is
known. The URL the CLI prints (`?project=<id>`) opens the same place.

## Keyboard Navigation

- `Cmd+K` / `Ctrl+K` — open the search modal (layers, files, findings)
- `Enter` — jump to the selected search result
- `Escape` — close the search modal or comment composer
- `Cmd+Enter` / `Ctrl+Enter` — save the comment in the composer

## Selecting Lines

Click any added or deleted line to open the comment composer anchored to that
line. The comment icon in a file header opens a file-level composer. Added
lines anchor to new-file line numbers, deletions to old-file numbers.

## Comments

Lines can receive comments through the inline composer.

Comment behavior:

- clicking an added/deleted line opens the composer under that line
- the comment icon in the file header opens a file-level composer
- `Cmd+Enter` on macOS saves, `Ctrl+Enter` elsewhere
- `Escape` closes the composer without saving
- comments can be resolved from the diff (`Resolve` on the comment block) or
  by the AI agent; resolved comments show a green `Resolved ✓` badge
- the header shows the unresolved count for the active review

API:

```txt
POST   /api/sessions/{id}/feedback
DELETE /api/sessions/{id}/feedback/{feedbackID}
PATCH  /api/sessions/{id}/feedback/{feedbackID}/resolve
GET    /api/sessions/{id}/agent-payload
```

Agent payload includes comment ID and resolved status:

```json
{
  "comments": [
    {
      "id": "abc123",
      "filePath": "main.go",
      "startLine": 1,
      "endLine": 2,
      "body": "Rename this for clarity.",
      "createdAt": "2026-05-15T...",
      "resolved": false,
      "resolvedAt": null
    }
  ]
}
```

The `id` field lets agents call `resolve_feedback` after processing each comment.

## Submit Review

`Submit review` sends unresolved review comments to agent. Reviews are unlimited — reviewer can submit multiple times per session.

Behavior:

- submitting with zero unresolved comments is allowed (the agent receives an
  empty comment list), though there is nothing to act on
- only unresolved comments are included (resolved comments are excluded)
- publishes `review_submitted` event
- each submit creates a new event; agent picks up all via `get_pending_events`
- comments remain editable after submit; reviewer can add more and submit again

API:

```txt
POST /api/sessions/{id}/submit-review
POST /api/projects/{projectID}/sessions/{id}/submit-review
```

Submitted review includes:

- session ID
- comments
- submitted timestamp
- repo path
- touched files
- summary

## Explain Selection

Explanation requests are an API/MCP surface; the current web UI does not
create them (comments + submit cover the human-to-agent loop). Agents and
scripts can still use the endpoints:

```txt
POST /api/sessions/{id}/explain
GET  /api/sessions/{id}/explanation-requests
GET  /api/sessions/{id}/explanations
POST /api/sessions/{id}/explanations
```

Flow:

1. A client posts an explain request for a line range.
2. Agent sees the request via MCP (`explanation_requested` event).
3. Agent submits an explanation (`submit_explanation`).
4. The explanation is stored on the session and surfaced in events.

## MCP Server

Start MCP server:

```sh
./letsreview mcp
```

Default HTTP address:

```txt
127.0.0.1:55492
```

Override:

```sh
./letsreview mcp -addr 127.0.0.1:6000
```

MCP protocol is JSON-RPC over stdio. It implements:

- `initialize`
- `ping`
- `tools/list`
- `tools/call`
- `subscriptions/listen` (for MCP clients that support async notifications)

Protocol version:

```txt
2024-11-05
```

Server info:

```txt
name: letsreview
version: 0.1.0
```

Capabilities advertised in `initialize`:

- `tools`
- `subscriptions`

## Event Model

All review activity is tracked as events. Each event has a monotonically increasing `seq` number.

Event types:

- `explanation_requested` — reviewer asked for explanation on code lines
- `explanation_submitted` — agent submitted explanation for code lines
- `review_submitted` — reviewer submitted comments

Events are stored in memory per session. Agent reads them via `get_pending_events` (non-blocking poll).

## MCP Tools

### `request_code_review`

Starts HTTP server if needed, registers repo, creates review session, opens browser, returns session info with event cursor.

Input:

```json
{
  "repoPath": "/absolute/path/to/repo",
  "mode": "working",
  "baseRef": "",
  "headRef": ""
}
```

`mode` can be:

- `working`
- `staged`
- `refs`

For `refs`, provide `baseRef` and `headRef`.

Output includes:

- `sessionId`
- `url`
- `projectID`
- `files`
- `summary`
- `lastEventSeq`

After this returns, periodically call `get_pending_events` with `sessionId` and `lastEventSeq` to detect new events.

### `get_pending_events`

Non-blocking poll for new events. Returns immediately — never blocks. Call this periodically between user interactions.

Input:

```json
{
  "sessionId": "...",
  "afterSeq": 0
}
```

Use `lastEventSeq` from `request_code_review` for initial `afterSeq`. Update `afterSeq` to the latest `seq` from returned events on each call.

Output:

```json
{
  "sessionId": "...",
  "events": [
    {
      "seq": 1,
      "type": "explanation_requested",
      "sessionId": "...",
      "explanationRequest": {
        "id": "...",
        "filePath": "main.go",
        "startLine": 12,
        "endLine": 18
      }
    }
  ],
  "count": 1,
  "lastSeq": 1
}
```

Event types in `events` array:

- `explanation_requested` — reviewer wants explanation (has `explanationRequest` field)
- `explanation_submitted` — agent submitted explanation (has `explanation` field)
- `review_submitted` — reviewer submitted comments (has `review` field with comments array)

### `get_review_result`

Returns the latest submitted review for a session. Call after `get_pending_events` returns a `review_submitted` event.

Input:

```json
{
  "sessionId": "..."
}
```

Returns submitted review or error if no review submitted yet. Multiple reviews can be submitted per session; this returns the most recent.

### `cancel_review`

Input:

```json
{
  "sessionId": "..."
}
```

Current behavior returns cancelled status. It does not remove server state.

### `resolve_feedback`

Mark a feedback comment as resolved after the AI agent has applied the requested change. The comment remains visible in the web UI with a resolved indicator (green badge, dimmed). Submit review only sends unresolved comments.

Input:

```json
{
  "sessionId": "...",
  "commentId": "abc123"
}
```

Returns `resolved` status. Returns error if session or comment not found.

### `submit_explanation`

Submit an explanation for specific code lines. Call when `get_pending_events` returns an `explanation_requested` event.

Input:

```json
{
  "sessionId": "...",
  "filePath": "main.go",
  "startLine": 12,
  "endLine": 18,
  "explanation": "This changes validation path..."
}
```

Creates `explanation_submitted` event. Explanation appears inline in reviewer's browser.

## Agent Flow

Recommended agent flow:

1. Call `request_code_review` → get `sessionId` + `lastEventSeq`
2. Periodically call `get_pending_events` with `sessionId` + `afterSeq`
3. On `explanation_requested` → call `submit_explanation`
4. On `review_submitted` → call `get_review_result` to get comments
5. Apply each comment as a code change, then call `resolve_feedback` with the comment `id`
6. Update `afterSeq` from `lastSeq` after each poll

## HTTP API Summary

Change-stack endpoints (what the web UI uses):

```txt
GET /api/change-stack/overview                     (default project)
GET /api/projects/{projectID}/change-stack/overview
GET /api/projects/{projectID}/change-stack/revision
GET /api/projects/{projectID}/change-stack/layers/{layerID}
GET /demo.json                                     (bundled demo stack for static preview)
```

`overview` returns the whole stack view model: PR card, stats, summary,
findings, pre-merge checks, security review, and summarized layers (sections
dropped). `layers/{layerID}` returns one layer with full diff sections.
`revision` returns a cheap revision key used for 2s polling. Layer grouping
(`--layers-json`), findings/diagrams/blast radius (`--findings-json`), and
the review scope (`--base`, default working tree) are set from the CLI flags
of the owning server process.

Legacy/default-project routes:

```txt
GET    /api/health
GET    /api/live
GET    /api/sessions
POST   /api/sessions
GET    /api/sessions/{id}
DELETE /api/sessions/{id}
POST   /api/sessions/{id}/explain
POST   /api/sessions/{id}/feedback
DELETE /api/sessions/{id}/feedback/{feedbackID}
PATCH  /api/sessions/{id}/feedback/{feedbackID}/resolve
GET    /api/sessions/{id}/agent-payload
POST   /api/sessions/{id}/submit-review
POST   /api/sessions/{id}/explanations
GET    /api/sessions/{id}/explanations
GET    /api/sessions/{id}/explanation-requests
```

Project-scoped routes:

```txt
POST   /api/projects
POST   /api/projects/{projectID}/heartbeat
GET    /api/projects/{projectID}/live
GET    /api/projects/{projectID}/sessions
POST   /api/projects/{projectID}/sessions
GET    /api/projects/{projectID}/sessions/{id}
DELETE /api/projects/{projectID}/sessions/{id}
POST   /api/projects/{projectID}/sessions/{id}/explain
POST   /api/projects/{projectID}/sessions/{id}/feedback
DELETE /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}
PATCH  /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/resolve
GET    /api/projects/{projectID}/sessions/{id}/agent-payload
POST   /api/projects/{projectID}/sessions/{id}/submit-review
POST   /api/projects/{projectID}/sessions/{id}/explanations
GET    /api/projects/{projectID}/sessions/{id}/explanations
GET    /api/projects/{projectID}/sessions/{id}/explanation-requests
```

## Context Lines

Git diff context defaults to 3 lines.

`ContextLines` is accepted by server request structs and query parsing for live diff. Values:

- `<= 0` becomes `3`
- `> 200` becomes `200`

## State And Persistence

Server state is in memory:

- projects
- sessions
- comments (with resolved status)
- review events (explanation_requested, explanation_submitted, review_submitted)
- explanations
- explanation requests
- change-stack build cache (keyed by git revision, invalidated on change)

Browser state (viewed files, UI selections, composer drafts) is in memory per
tab; refreshing the page resets it. The hash route (project + layer + file)
is the shareable part of the URL.

Restarting server loses in-memory state.

## Static Assets

By default, web UI is embedded from:

```txt
internal/server/web
```

For development, override static root:

```sh
WEB_UI_ROOT=/path/to/web/root ./letsreview /path/to/repo
```

## Safety Boundaries

`letsreview`:

- reads Git metadata/diffs
- does not initialize repos
- does not commit
- does not stage files
- does not run agents directly
- does not call remote AI APIs
- binds localhost unless configured otherwise

Agent behavior happens outside this binary. MCP only passes review requests/results.

## PID File

Server PID file location:

```txt
~/.local/share/letsreview/server.pid
```

Format: one entry per line (`<pid> <addr>`).

```txt
12345 127.0.0.1:55492
12346 127.0.0.1:55492
```

Each `letsreview` server process appends its PID on start. On exit, it removes its own entry. If the file becomes empty, it is deleted.

`letsreview stop` reads all entries, kills live processes, removes stale entries.

## Troubleshooting

### `listen on 127.0.0.1:55492` fails

Another server may already be running. Current CLI tries to join it by registering repo. If join also fails, use different address:

```sh
./letsreview -addr 127.0.0.1:6000 /path/to/repo
```

### Non-Git directory error

Path must already be Git repo:

```sh
git -C /path/to/repo rev-parse --show-toplevel
```

If this fails, fix repo outside `letsreview`.

### No diff shown

Check current mode:

- Working tree (default): needs working tree changes vs `HEAD`.
- `--base` range (e.g. `main...HEAD`): the range must exist and differ — a
  clean working tree is fine, the diff comes from the refs.
- Staged (sessions API): needs staged changes.
- Refs (sessions API): both refs must exist and differ.

### Comments missing after restart

Expected for now. Server state is in memory.

### MCP cannot connect

Make sure address matches:

```sh
./letsreview mcp -addr 127.0.0.1:55492
```

If MCP starts HTTP server itself, it uses same address value.

## Development Checklist

Before changing code:

```sh
git status --short
```

After Go changes:

```sh
gofmt -w <changed-go-files>
GOCACHE=/private/tmp/letsreview-gocache go test ./...
GOCACHE=/private/tmp/letsreview-gocache go vet ./...
```

Before release/build:

```sh
GOCACHE=/private/tmp/letsreview-gocache go build .
```
