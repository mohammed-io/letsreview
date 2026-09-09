# letsreview × CodeRabbit Revamp — Design Spec

Date: 2025-09-09
Status: Approved in brainstorming (all sections)

## 1. Goal

Rebuild letsreview into a CodeRabbit-style AI diff review view:

- An **embedded agent** (opencode / pi / codex CLI, one-shot subprocess) automatically
  produces a full walkthrough of the working diff: change categories/grouping,
  per-file summaries + explanations, inline findings with severity (including bug
  detection), and a session-level risk verdict.
- The **web UI is fully redesigned** CodeRabbit-style, still canvas-rendered for diff
  lines, with vertical project tabs for multiple open projects on one URL.
- The **MCP surface stays the only human-feedback path** and gains read tools so a
  harness agent (e.g. opencode) can query what is there / what has changed.
- Build order is **UI-first with mock walkthrough fixtures**, so visual progress is
  visible and judgeable before backend work begins.

## 2. Non-goals

- gpu-lexer syntax highlighting — reserved for a later phase, not this revamp.
- Long-running agent sessions / context reuse between runs (one-shot only; the seam
  in `internal/agent` allows adding it later).
- SSE/WebSocket transport — polling stays.
- Any network code transmission — agent CLIs run locally; no cloud APIs.
- Replacing the human feedback loop with agent output.

## 3. Core decisions (locked in brainstorming)

| Topic | Decision |
|---|---|
| Feedback flow | C — embedded agent does automatic analysis; MCP stays sole human-feedback path |
| Agent output | D — full walkthrough + **per-patch (hunk) explanations grouped by feature domain** (not file-type buckets) + inline findings w/ severity + bug detection + session risk verdict, strict detail |
| Runner | One-shot subprocess behind Go interface; auto-detect order opencode → pi → codex |
| Config | `~/.letsreview/` global + `<repo>/.letsreview/`; flags > env > repo > global > auto-detect; TOML via `BurntSushi/toml` (approved dep) |
| Style files | `style.md` global + repo, concatenated into every analysis prompt |
| Triggers | Debounced (~8s quiet), single in-flight + queue, cache by diff hash, manual re-analyze, focus-gated |
| Focus definition | window `focus` event AND `document.visibilityState === "visible"` AND project tab selected; server TTL 5s on heartbeats |
| Projects | Vertical tabs, one URL; CLI join AND in-UI `+` add (`POST /api/projects`) |
| Keybindings | **All existing keybindings survive unchanged**; new ones additive; shortcuts modal extended |
| Build process | Phased strangler (Approach 2); every phase ships green |

## 4. Architecture

New packages:

```
internal/agent     — Backend interface, one-shot backends (opencode/pi/codex),
                     prompt builder, output parser + validator, Walkthrough schema
internal/analysis  — Engine: per-project state machine, debounce, focus gating,
                     caching, retries, events
```

Unchanged: `internal/gitdiff` (input signal), MCP stdio protocol + feedback tools,
store/event-log backbone (extended), canvas-only-diff-lines rule, default bind
`127.0.0.1:55492`, multi-project join protocol.

## 5. Walkthrough schema (the contract)

Shared by store, HTTP API, MCP tools, UI, and mock fixtures. Written once, frozen in
phase 1, mirrored as JSON fixtures before any backend exists.

```go
type Walkthrough struct {
    DiffHash    string  // sha256 of analyzed diff text
    Backend     string  // "opencode" | "pi" | "codex"
    Model       string  // actual model id used
    Risk        struct {
        Level     string // "low" | "medium" | "high"
        Rationale string
    }
    Layers []struct {         // ordered, domain-named reading groups (CodeRabbit "layers")
        Order                         int
        Key, Label, Icon, Description string
        Patches []PatchRef            // feature-domain grouping of hunks, not file-type buckets
    }
    Patches []struct {      // walkthrough unit = one hunk ("diff patch"), not a file
        FilePath                     string
        HunkIndex                    int    // index into the file's hunks
        StartLine, EndLine           int    // new-side range of the hunk
        LayerKey                     string
        Summary                      string // one-liner for the grouped list
        Explanation                  string // short prose rendered above that hunk
    }
    Findings []struct {
        ID       string
        FilePath string
        StartLine, EndLine int
        Severity string // critical | warning | nit | info
        Kind     string // bug | style | perf | security | question
        Title, Body, Suggestion string // body = problem → why → fix
    }
    GeneratedAt time.Time
    DurationMs  int64
    Truncated   bool
}
```

Parsing rules (never trust the LLM): extract JSON (fenced or first-`{`→last-`}`),
unmarshal, clamp finding line ranges to file bounds, drop findings on unknown files,
re-key IDs with our hashes. Invalid output → one automatic retry with the error
appended; second failure → error state (diff still renders).

Big diffs: under ~150KB single run; above, chunk by files (parallel cap 3), merge,
categories+risk from a cheap final merge pass; `Truncated` set if any file skipped.

Dismissed findings: human dismissal keyed by fingerprint (path+lines+title hash),
survives re-runs of unchanged code. Per-run timeout default 120s; cancel kills the
process group.

**Grouping semantics (v3, owner-directed, mirrors CodeRabbit's rail)**: the walkthrough
is organized as ordered **layers** — 3–6 domain-named groups (e.g. "Product shell and
canonical sharing", "Recording, recovery, and finalization", "Media, analytics, and
transcription"), plus a trailing "Additional changes" catch-all. Fixed rail entries
rendered above the layers: **Overview** (risk verdict + stats) and **Security**
(security-kind findings + touched auth/input/permission surfaces). Layer labels are
domain phrases (≤ 7 words), never file-type buckets (no "ui/tests/docs"). Files-touched
and per-severity finding counts per layer are COMPUTED from patches+findings by our
code, never by the model. Every walkthrough unit below layer level is a patch
(file + hunk), so a file touched by two features appears in both layers at hunk
granularity.

## 6. Agent runner

```go
type Backend interface {
    Name() string
    Available() bool // binary on PATH
    Run(ctx context.Context, model, prompt string) (string, error)
}
```

| Backend | Command | Model flag |
|---|---|---|
| opencode | `opencode run [--model <m>] "<prompt>"` | `--model` |
| pi | `pi -p [-m <m>] "<prompt>"` | `-m` |
| codex | `codex exec [-m <m>] "<prompt>"` | `-m` |

Exact flag spellings verified against installed CLIs in implementation (tested).

Prompt = strict-JSON preamble + schema + style files (global then repo) + unified
diff + context (repo name, diff stats).

**Layer prompt recipe**: two-stage analysis — stage A summarizes each patch
(mechanical, chunkable); stage B reads all patch summaries, clusters them into 3–6
layers, names them as domain phrases, orders by reading importance, assigns every
patch exactly once, stragglers to "Additional changes". The prompt embeds a few-shot
example of the target layer shape (real CodeRabbit output for the fixture diff).
Validation enforces: every patch assigned exactly once, unknown patches rejected,
counts recomputed server-side.

## 7. Analysis engine

Per-project state machine: `idle → debouncing → running → idle`, `pendingRun` flag,
`failed` overlay.

- Diff hash change (idle, focused) → 8s debounce (reset on change) → run
- Change while running/debouncing → `pendingRun = true`
- Debounce fires while unfocused → stay scheduled
- Focus arrives + pendingRun → 2s debounce → run
- Failure → `failed` overlay; next change or manual re-analyze retries
- Manual re-analyze forces immediate run regardless of focus
- Same hash never re-runs (cache first)

**Focus model**: UI poll carries `?focused=1` only while window focus + visible +
tab selected. Server: `lastFocusedAt` per project, focused = heartbeat within 5s.
MCP `request_code_review` browser counts via its own poll.

**Caching**: walkthrough per project keyed by diff hash, `current` pointer + LRU 5.

**Events**: `walkthrough_updated`, `analysis_failed` into the existing event log.

## 8. Config resolution

```
~/.letsreview/config.toml, ~/.letsreview/style.md
<repo>/.letsreview/config.toml, <repo>/.letsreview/style.md
```

Keys: `agent`, `model`, `timeout_sec` (120), `debounce_sec` (8), `max_diff_kb` (150).

Precedence per key: CLI flags (`--agent --model --timeout --debounce`, root + `mcp`
subcommands) > env (`LETSREVIEW_AGENT`, `LETSREVIEW_MODEL`) > repo config > global
config > auto-detect (first of opencode → pi → codex on PATH, that CLI's default
model). Config re-read at each analysis start (hot model swap, no restart). Style
files always concatenated (global first, repo second) — never overridden. TOML
parsed with `BurntSushi/toml` (approved dependency).

## 9. MCP surface

Existing six tools unchanged. Added read tools:

| Tool | Purpose |
|---|---|
| `list_projects` | projects with diff hash/stats, active sessions |
| `get_project_state` | walkthrough status (idle/running/scheduled/failed), risk, finding counts by severity, unresolved feedback count |
| `get_current_diff` | live unified diff + hash, mode-aware |
| `get_walkthrough` | full payload, optional severity filter, respects dismissals |

New events: `walkthrough_updated`, `analysis_failed`. `request_code_review` response
gains `walkthroughStatus`. Agent findings never write feedback — two lanes, distinct.

Doc-sync rule applies: `internal/mcp/server.go` descriptions, `HANDBOOK.md` MCP
section, `README.md` tools table updated together in the same phase.

## 10. HTTP API

New: `GET /api/projects` (tab strip data incl. walkthrough status/hash/risk),
`GET /api/projects/{id}/walkthrough` (current or `?hash=`),
`POST /api/projects/{id}/analyze` (force), `PATCH /api/projects/{id}/findings/{fid}`
(`{dismissed}`).

Changed: `GET /api/projects/{id}/live` gains `?focused=1` + walkthrough status/hash
in response; `POST /api/projects` reused by UI `+` modal (validates repo).

Deleted once new UI stops using them: legacy un-scoped routes (`/api/live`,
`/api/sessions*`, …) and the app.js URL-rewrite hack.

## 11. UI design

**React SPA** (owner-directed, supersedes canvas): vite + React in
`internal/server/web/src/`. Development runs `vite dev` (HMR) proxying `/api` and
`/fixtures` to the Go server; production embeds `dist/` via `go:embed` — one Go
binary, no runtime node deps. Diff rows are DOM (React components); add a lightweight
custom virtualization hook only if the 146-file fixture diff demonstrably stutters.

Layout (React components): left vertical project tabs (repo name + dirty badge,
active = focus source, `+` add modal) · walkthrough header (risk badge + rationale,
backend·model chip, generated-at + update flash, `⟳ Analyze`, status pill incl.
`truncated ⚠`) · **layers rail** mirroring CodeRabbit: fixed entries Overview (risk +
stats) and Security (security-kind findings count), then ordered layer rows — number
chip, domain label, meta chips `N files touched` + per-severity count chips (colored
dot + count, computed client-side from patches+findings) — trailing "Additional
changes" catch-all; clicking a layer filters the diff to its patches · diff column:
per-patch explanation cards above each hunk, findings with severity dots + kind chips,
expandable problem→why→fix, dismiss/restore, comment pins for human feedback.

Two lanes, never conflated: agent findings (severity dot 🔴🟠🔵⚪ + kind chip,
expandable problem→why→fix, copy suggestion, dismiss) vs human feedback (blue family
💬, existing selection→comment flow).

Keybindings: ALL existing bindings survive byte-identical behavior (j/k,
shift+arrow selection, ⌘+Enter, everything in the shortcuts modal). Additive: enter
expand, `d` dismiss, `c` comment, `p`/`P` cycle projects, `1-9` category filter,
`r` re-analyze. Shortcuts modal extended.

Degraded states (diff always renders): pending → shimmer; failed → retry pill; no
agent on PATH → persistent banner; truncated → ⚠ chip; mock mode (see phases).

Theme: extend existing `canvasTheme` tokens; severity/category palette shared
canvas+DOM via CSS custom properties.

## 12. Phases (UI-first, per owner request)

| # | Phase | Lane | Ships |
|---|---|---|---|
| 1 | **UI revamp with mock walkthrough** — schema fixtures + generator survive; rendering migrated to React SPA (vite, HMR dev, embedded dist); layers rail, patch cards, findings, keybindings ported to React | GLM 5.3-flash | Visible CodeRabbit look, judgeable |
| 2 | HTTP surface — new endpoints serving fixture-backed walkthrough from store; UI switches to real endpoints (mock mode stays) | Go implementer | Real API, mock data |
| 3 | Agent runner + config — `internal/agent`, `.letsreview/` resolution, TOML, style files, prompt builder, parser/validator | Go implementer | Real analysis, wired to UI |
| 4 | Analysis engine — state machine, debounce, focus gating, cache, events, re-analyze | Go implementer | Live auto-analysis |
| 5 | MCP read tools + doc sync (`server.go` descriptions, HANDBOOK, README together) | Go implementer | Harness agents can read state |
| 6 | Polish — failure/empty states, legacy route removal, shortcuts modal, keybinding regression pass, Playwright flows | GLM 5.3-flash + reviewer | Final |

Every phase: go test/vet/build green + reviewer gate. UI phases verified with
Playwright screenshots; keybinding regression is a per-phase check.

## 13. Testing

Go table tests (observable behavior): parser/validator canned outputs; engine state
machine with fake backend + fake clock; config precedence matrix over tmp dirs;
walkthrough cache + dismissal fingerprints; HTTP handlers; MCP tools + events.
UI: Playwright flows + screenshots per UI phase (no JS unit infra — YAGNI).
Repo gate: `GOCACHE=/private/tmp/letsreview-gocache go test ./... && go vet ./... && go build .`

## 14. Risks

- Agent CLI flag drift → backends are thin + command construction is table-tested;
  runtime `Available()` probe.
- LLM JSON garbage → parser never trusts, retry once, failure never blocks diff.
- GLM 5.3-flash UI quality → per-phase Playwright screenshots reviewed by owner +
  reviewer agent before merge to next phase.
- Mock-first schema drift → fixtures frozen in phase 1 are the contract; backend
  phases must unmarshal them unchanged (test asserts it).
