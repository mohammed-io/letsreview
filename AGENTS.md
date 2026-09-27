# AGENTS.md

## Role

You are working on `letsreview`: Go CLI + local web UI + MCP server for human-in-loop code review.

## Hard Rules

- Use Go stdlib first. Add deps only with clear need.
- Never run `git init` in app/runtime code. App inspects existing repos only.
- Never overwrite user changes. Check `git status --short` before edits.
- Prefer small pure funcs, table tests, observable behavior tests.
- Use `gofmt` on Go changes.
- Web UI is a React SPA: vite dev server with HMR in development (proxies /api to the Go server), `dist/` embedded in the Go binary via go:embed when built.
- Verify UI with chrome-devtools MCP only. NEVER write Playwright scripts.
- Do not store secrets. Do not send code to network APIs by default.
- Default localhost bind: `127.0.0.1:55492`.
- Keep multi-project flow: new CLI process should join existing server via `/api/projects`.

## Doc Sync (Important)

- When MCP tools change: update `HANDBOOK.md` MCP Tools section, `README.md` MCP tools table, and tool description in `internal/mcp/server.go` all together.
- When CLI interface changes: update `HANDBOOK.md` CLI Flags, `README.md` CLI section.
- When HTTP API changes: update `HANDBOOK.md` HTTP API Summary and relevant behavior sections.
- When web UI behavior changes: update `HANDBOOK.md` relevant sections.
- Never leave docs out of sync with code. Stale docs are a bug.
- `README.md`: quick value + install/run. No implementation detail.
- `HANDBOOK.md`: complete usage, behavior, and API reference.
- Avoid stale claims about persistence, auth, cloud AI, or repo initialization.

## Verify

```sh
GOCACHE=/private/tmp/letsreview-gocache go test ./...
GOCACHE=/private/tmp/letsreview-gocache go vet ./...
GOCACHE=/private/tmp/letsreview-gocache go build .
```

## Architecture

- Root package: user CLI, starts/join local web server, and `mcp` subcommand for stdio server mode.
- `internal/gitdiff`: Git diff command + unified diff parser.
- `internal/server`: HTTP API, adapters over `internal/store` (SQLite) and `internal/config`.
- `internal/server/web`: embedded browser UI.

## Runtime Model

- `letsreview <repo>` requires an explicit repo path. No args shows help.
- First CLI process owns HTTP server.
- Later CLI processes register extra repos with same server and heartbeat.
- UI shows live working tree diff; pipeline status streams via SSE with 2s polling fallback.
- All state persists in SQLite at `~/.letsreview/letsreview.db` (`--db`/config/`LETSREVIEW_DB` override): projects, branches, pipeline runs, sessions, summaries, comments, explanations, events. Deleting a branch cascades its pipeline data; comment history survives (session/branch linkage NULLed, branch_name snapshot kept).
- Submit review sends only unresolved comments to MCP agent.
- Agent reads approved comments via `get_feedback` and closes them via `mark_feedback_applied`; feedback goes stale on diff change or a newer review.

## Agent skills

### Issue tracker

Issues live in Linear (workspace Qalam I/O, team Qalam I/O) via Linear MCP tools. See `docs/agents/issue-tracker.md`.

### Triage labels

Default five canonical labels (`needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). See `docs/agents/triage-labels.md`.

### Domain docs

Single-context (`CONTEXT.md` + `docs/adr/` at repo root). See `docs/agents/domain.md`.
