# letsreview

AI agents write hundreds of lines per commit. `letsreview` gives you a fast, local web UI to review all of it — your diff grouped into capability layers, review findings pinned to the exact lines they report, and one-click submission back to your agent. No pull requests, no manual change referencing.

![letsreview screenshot](./screenshot.png)

**The problem:** Your agent just rewrote half the codebase. You could make a branch, open a pull request, and review it there. But that flow was built for humans collaborating asynchronously, not for reviewing your own agent's work in real time.

**The fix:** Start a review session from your terminal (or let your agent start it). Review the layered diff in your browser. Leave line comments, resolve them as the agent fixes things, hit submit. Your agent gets the feedback and keeps going.

## Philosophy

I find it awkward to review code in my IDE. IDEs are for writing code. When I'm in one, I'm in "code mode" — I want to build, not judge. GitHub UI puts me in "review mode." That's why PRs work: different context, different mindset.

The chat pane in your IDE would achieve the same outcome as this one — if you don't mind reviewing the code in your IDE! In addition to mindset switching; I am a TUI guy, I prefer driving agents from terminal harnesses like Claude Code, Codex, or OpenCode. `letsreview` gives me a review-mode experience in the browser without going through a PR flow that was designed for async human collaboration.

## Install

```sh
go install github.com/mohammed-io/letsreview@v0.0.5 github.com/mohammed-io/letsreview/cmd/letsreview-append@v0.0.5
```

One command installs both binaries: `letsreview` (CLI + server) and
`letsreview-append` (the single tool pipeline agents report rows through —
a stdin CLI plus an MCP stdio server mode the run wires into agent
harnesses; it must be on your `PATH` for the agy harness to invoke it).
One-time agy setup: headless agy runs deny MCP tools they cannot prompt
for, so add a single scoped allow-rule — `mcp(letsreview-append/*)` —
under `permissions.allow` in the agy settings. No other grants are
needed (`codex` and `opencode` work with zero setup).

Or build from source:

```sh
git clone https://github.com/mohammed-io/letsreview.git
cd letsreview
make build
```

The binary goes into `$GOPATH/bin` (usually `$HOME/go/bin`). Add it to your `PATH` if needed.

## Quick start

```sh
letsreview /path/to/repo
```

Opens a browser showing your working tree diff as a change stack — overview, per-layer diffs, blast radius. Click lines, write comments, submit. Your agent picks up the feedback through MCP.

Review a branch instead of the working tree, with AI-generated layers, summaries, security analysis, and findings:

```sh
letsreview layers /path/to/repo --base main...HEAD   # layers + describe + security + review outputs, merged into findings-output.json
letsreview /path/to/repo --layers-json layers-output.json --findings-json findings-output.json
```

Read the findings and the reviewer's comments back from a running server:

```sh
letsreview findings /path/to/repo --severity critical,major
letsreview comments /path/to/repo --json
```

You can also let the agent kick things off — it calls `request_code_review`, your browser opens, and it waits for your review.

## How it works

```
  Your agent                letsreview               You
  (Claude/Codex/     stdio JSON-RPC         HTTP + browser
   OpenCode)          (MCP tools)
      │                    │                      │
      │ request_code_review│                      │
      │───────────────────►│ opens browser        │
      │                    │─────────────────────►│
      │                    │                      │ review code,
      │                    │                      │ write comments
      │                    │  submit review       │
      │                    │◄─────────────────────│
      │ get_pending_events │                      │
      │───────────────────►│                      │
      │ review_submitted   │                      │
      │◄───────────────────│                      │
      │                    │                      │
      │ get_review_result  │                      │
      │───────────────────►│                      │
      │ { comments, ... }  │                      │
      │◄───────────────────│                      │
```

You can submit multiple reviews per session. Each one creates a new event the agent receives. No one-shot lockout.

## CLI

```sh
letsreview <repo>
```

```
-addr string            listen address (default "127.0.0.1:55492")
-allow-remote           allow a non-loopback listen address (no authentication — expect a warning)
-db string              SQLite file for the review store (default: config [db].path, then LETSREVIEW_DB, then ~/.letsreview/letsreview.db)
-open                   open browser automatically (opt-in; default silent)
-layers-json string     layer grouping JSON — groups the diff into capability layers
-findings-json string   findings JSON (merged security + review) — inline findings, diagrams, blast radius
-base string            base ref or range to review (e.g. main...HEAD) instead of the working tree
-generate-layers        generate the JSONs with the AI pipeline in the background while serving
-clear-cache            delete cached review artifacts (generated JSONs, run snapshots, pipeline state) before serving
-reasoning string        reasoning effort for all passes (low|medium|high, default harness default)
-second-opinion string  when corroborating second-opinion models run: off|auto|always (default off)
--version               print version, stamped commit and Go version, then exit
```

`letsreview layers` runs five passes (lean layering, then summaries, diagrams, security, and strict review in parallel — all on agy/gemini by default). Security, Review, and Diagrams each read bounded per-layer JSONL files from the full diff in one agent invocation per pass, with their own `--<pass>-bin` / `--<pass>-model` overrides and `--diff-file` to replay a captured diff. Review agents run read-only against staged inputs in an enforced sandbox — they may read only designated staged inputs and project Markdown documentation (including `AGENTS.md` and standards), and never run commands, tests, or builds. They report rows through the `letsreview-append` MCP server the run stages into the harness: `add` appends compact JSON rows (the model's fields plus an `id` it chooses; batched per call, shape-checked) to the run's `output/result.jsonl` (the only writable path) and `del` retracts by id; Go folds that log into each pass artifact by id, where an empty log is a valid empty result. Harnesses that cannot write (codex, read-only) answer on stdout instead. Supported harnesses: agy (`--sandbox`), codex (`exec -s read-only`), and opencode (`run --format json`, no sandbox facility — prefer the sandboxed two for untrusted diffs); others fail closed. A repo path is required. Running without arguments shows help. The UI shows per-pass generating states with timings and retry buttons while the pipeline runs.

Harness, model, server address, and second-opinion settings can also live in TOML config files (`~/.letsreview/config.toml`, `<repo>/.letsreview/config.toml`); explicit flags win over config, config wins over environment variables — the full key reference is in the [HANDBOOK](./HANDBOOK.md#configuration). `letsreview init` writes a starter config (`letsreview init -g` for the global one); an existing file is never overwritten without `--force`.

Merged-and-deleted branches leave stale rows in the review database. `letsreview sweep` cleans them up — dry run by default, `--live` to delete, `--merged` to also drop fully merged branches — and the server sweeps gone branches on every boot. Comment history always survives a sweep.

Old pipeline runs are pruned under a retention policy — the newest 20 per project plus anything newer than 30 days survive; the server applies it on boot and after every run, and `letsreview prune` applies it on demand (dry run by default, `--live` to delete, `--vacuum` to reclaim disk space). Comment history always survives a prune.

Two operators' helpers round out the CLI: `letsreview doctor` checks the local setup (config files, review database and its lock, pass harnesses on PATH, running server, git) one PASS/FAIL line at a time with a fix hint per failure, and `letsreview status` prints a read-only summary of the running server — per project the registered path, branches, latest pipeline run and unresolved comment count (`--json` for the raw payload). Diagnostics are structured JSON logs on stderr, tiered by `--log-level debug|info|warn|error` or `LETSREVIEW_LOG` (flag wins).

### Multiple repos in one server

The first `letsreview` process starts the server. If you run another one with the same address, it registers its repo with the existing server instead of starting a second one. All repos share one UI, each under its own `#/project/<id>/…` URL — there is no default project. The bare server URL lists every active project, where you can open or close them; closed projects are deleted from the SQLite review store (their sessions and comments go with them).

### In the UI

- `Cmd+K` / `Ctrl+K` — search layers, files, findings
- click an added/deleted line — comment on it (`Cmd+Enter` saves)
- `Escape` — close composer or search

## MCP tools

Run the MCP server:

```sh
letsreview mcp
```

The MCP server talks to your review server over HTTP: if one already listens on the address (`--addr`, default `127.0.0.1:55492`), it joins it and registers reviewed repos through the same API the CLI uses; if nothing listens, it starts an embedded server on that address backed by the configured review database (`--db`).

| Tool | What it does |
|------|-------------|
| `request_code_review` | Clarifies harness/model when unconfigured (`needs_input`), then creates session, opens browser, echoes what runs + returns `sessionId` + `lastEventSeq` |
| `get_pending_events` | Non-blocking poll for new events since last `seq` |
| `get_review_result` | Returns latest submitted review with unresolved comments, plus session staleness (`stale`/`staleReason` and a `warning` to relay when stale) |
| `get_feedback` | Returns the comments the reviewer sent to the agent ("Send to agent" gate), with fresh/stale anchors and the session's staleness verdict + warning |
| `mark_feedback_applied` | Closes a sent comment after applying it: resolves it and records the agent's note for the reviewer |
| `resolve_feedback` | Marks a comment as resolved after agent applies the change |
| `submit_explanation` | Responds to an explanation request from the reviewer |
| `cancel_review` | Cancels a review session (deletes it server-side; comment history survives) |

Events you can receive from `get_pending_events`:

- `explanation_requested` — reviewer selected code and wants an explanation
- `explanation_submitted` — agent sent an explanation back
- `review_submitted` — reviewer submitted comments
- `feedback_sent` — reviewer sent comments to the agent ("Send to agent"); read them with `get_feedback`
- `feedback_applied` — agent closed a sent comment and recorded its note

Full details in [HANDBOOK.md](./HANDBOOK.md).

## MCP client setup

First, make sure `letsreview` is on your `PATH`.

### Claude Code

Project-level `.mcp.json` or global `~/.claude/mcp.json`:

```json
{
  "mcpServers": {
    "letsreview": {
      "command": "letsreview",
      "args": ["mcp"]
    }
  }
}
```

### Codex (OpenAI)

`~/.codex/mcp.json`:

```json
{
  "mcpServers": {
    "letsreview": {
      "command": "letsreview",
      "args": ["mcp"]
    }
  }
}
```

### OpenCode

Project-level `opencode.json`:

```json
{
  "mcp": {
    "letsreview": {
      "command": "letsreview",
      "args": ["mcp"]
    }
  }
}
```

Everything runs locally over stdio. No API keys, no cloud.

## Development

```sh
# UI dev loop: Go API on :55492, vite (HMR) on :55491, then
# register a repo + open it in the browser:
make go-watch REPO=/path/to/git/repo
cd internal/server/web && npm run dev   # terminal 2
npm run review -- /path/to/git/repo     # terminal 3 (or any time)
npm run mcp                             # MCP Inspector playground (tools UI)

make web-build # build the web UI (embedded into the binary)
make build     # build binary
make test      # run tests
make vet       # run go vet
make clean     # remove binary
```
