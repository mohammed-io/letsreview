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

### Project identity and staleness

A **project is a repo path plus its current git branch** (QALAMIO-50): the
id is `md5(abs path + NUL + branch)`, so the same repo on two branches is
two projects with separate pipeline histories, and switching a repo's
branch and re-registering lands on that branch's existing project. Old
bookmarks with pre-v5 ids stop resolving — the projects list is the
recovery path.

A completed run's results are **stale** when either the live diff hash
differs from the run's, or the branch's HEAD commit moved (rebase, amend)
without changing the diff. The UI flags stale results as "from a previous
run" with regenerate affordances; retries re-run against a fresh
snapshot.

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

Development (HMR + Go live reload):

```sh
# terminal 1 — Go API on :55492, rebuilt/restarted on every .go change
# (needs `air`: go install github.com/air-verse/air@latest)
make go-watch REPO=/path/to/git/repo

# terminal 2 — vite dev server on :55491 (prod port minus one), proxying /api to :55492
cd internal/server/web && npm run dev
```

Or run the Go server without reload (`./letsreview /path/to/git/repo`).
A second backend on another port stays paired with its own vite:
`make go-watch REPO=/path/to/repo ARGS="--addr 127.0.0.1:55599"` plus
`LETSREVIEW_ADDR=http://127.0.0.1:55599 npm run dev` (vite on :55598).

Opening a project in dev: either take the URL the Go process prints
(`http://127.0.0.1:55492/#/project/<id>/overview`) and swap the port to
the vite one (`http://127.0.0.1:55491/#/project/<id>/overview`) — the
hash route (project + page) is the same on both servers — or let the
wrapper do it:

```sh
cd internal/server/web
npm run review -- /path/to/git/repo
```

`npm run review -- <path>` registers the repo with the running server (the
same idempotent `POST /api/projects` a CLI join uses) and opens the vite
overview URL in your browser. It never starts a server for you: with
nothing answering it exits non-zero and tells you to run
`letsreview <repo>` first. It honors `LETSREVIEW_ADDR` exactly like the
vite proxy (vite port = API port minus one), and `LETSREVIEW_NO_OPEN=1`
prints the URL instead of opening a browser.

The bare vite URL (`http://127.0.0.1:55491/`) also works: the API probe
reaches Go through the proxy and redirects to the `#/projects` list to
pick one.

#### MCP playground

`npm run mcp` (also from `internal/server/web`) is the interactive
playground for the MCP server: it builds the Go binary (`LETSREVIEW_BIN`
skips the build) and launches the official MCP Inspector against
`<bin> mcp -a <addr>` — UI at `http://localhost:6274` (Inspector 2.x;
sandbox on :6275), session token printed on start. Connect, browse the
tool schemas, call tools, and watch every JSON-RPC message in the
protocol pane. `LETSREVIEW_ADDR` selects the backend exactly like the
other dev scripts (the MCP server joins that server, or boots an embedded
one when nothing answers), and `LETSREVIEW_DB` gives the embedded mode a
scratch database.

Headless variants for scripts and CI-ish checks — everything after
`--cli` goes to the inspector CLI verbatim:

```sh
npm run mcp -- --cli --method tools/list
npm run mcp -- --cli --method tools/call --tool-name get_pending_events \
    --tool-arg sessionId=example --tool-arg afterSeq=0
```

`LETSREVIEW_ADDR` overrides the proxy target when a second letsreview instance
runs on another port (e.g. `LETSREVIEW_ADDR=http://127.0.0.1:55599 npm run dev`
serves vite on :55598, proxying to :55599).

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
letsreview is running at http://127.0.0.1:55492/#/project/89a35363ec8de7131a16c2ed7419999a/overview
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

-allow-remote
    Allow binding a non-loopback address (e.g. 0.0.0.0:55492). The local
    server has no authentication, so the root command refuses non-loopback
    binds at startup unless this flag is passed — and then prints a
    warning. Host/Origin pinning still applies to every request; see the
    Security model section under Operations.

-db string
    SQLite database file for the review store. Precedence: --db, then the
    config [db].path, then LETSREVIEW_DB, then ~/.letsreview/letsreview.db.
    ":memory:" opens an ephemeral in-memory database.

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
    Before serving, generate the layer/describe/security/review JSON with the AI
    pipeline (same passes as `letsreview layers`, in the background) and
    load each artifact as its pass lands. The UI shows per-pass generating
    states meanwhile. Per-pass `--layers-bin`/`--layers-model`,
    `--describe-bin`/`--describe-model`,
    `--security-bin`/`--security-model`, `--review-bin`/`--review-model`,
    `--diagrams-bin`/`--diagrams-model`
    overrides apply here too.

-clear-cache
    Delete the cached review artifacts before serving: the generated
    JSONs and per-run snapshots under the artifact directory plus the
    persisted pipeline state in the repo's git storage. Explicit
    --layers-json / --findings-json files are yours and are never touched.
    Also available on `letsreview layers` (clears --out plus the state).

-reasoning string
    Reasoning effort for all five passes (default: REASONING env or the
    harness default). Validated per harness: agy takes low|medium|high
    (--effort), codex takes low|medium|high|xhigh
    (-c model_reasoning_effort), opencode appends minimal|low|medium|high
    as a model #variant. Also available on `letsreview layers`.

-version
    Print the release version plus the stamped commit and Go toolchain,
    then exit — e.g. "letsreview version v0.1.0 (commit abc1234, go
    go1.25.5)". Release builds stamp the commit via -ldflags; plain source
    builds show only the version and Go version.
```

Global flag, valid on every subcommand:

```txt
-log-level string
    Log verbosity: debug|info|warn|error. Precedence: --log-level, then
    LETSREVIEW_LOG, then info. Applies to the whole process (CLI and the
    embedded server's diagnostics); see Logging.
```

### `letsreview init`

Writes a starter config file so you can edit it in place:

```sh
letsreview init                 # writes <cwd>/.letsreview/config.toml
letsreview init /path/to/repo   # explicit repo
letsreview init -g              # writes ~/.letsreview/config.toml
```

- Without `-g`/`--global` the target is the project config, so `<repo>`
  (default: current directory) must be a git repository — the project
  config lives inside the repo. `-g` ignores any repo argument and writes
  the global config instead.
- The file is written verbatim as the default template under
  [Configuration](#configuration). Created `.letsreview` directories get
  mode `0700`, the file itself `0644`.
- An existing config file is never overwritten (the CLI's hard rule): the
  command exits 1 naming the path; pass `--force` to replace it.

### `letsreview layers`

Generates the capability-layer, describe, security, and review JSON for a repo:

```sh
letsreview layers <repo> [--base main...HEAD] [--diff-file diff-example2] [-o dir] [--bin agy] [--model id]
```

Five passes, each its own state machine (`pending` → `running` →
`done`/`failed`), prompt, harness, and model. Layering runs first and
alone; describe, security, review, and diagrams then run concurrently once
grouping lands:

| Pass | Prompt | Default harness · model | Content |
|------|--------|-------------------------|---------|
| `layers` | capability grouping via manifest file IDs (titles, descriptions only — no prose, for speed) | `agy` · `gemini-3.8-flash-low` | layers JSON (grouping) |
| `describe` | per-hunk change digests with attention severity, per-file one-line summaries, two-sentence domain-language overview summary | `agy` · `gemini-3.8-flash-low` | merges into the layers JSON |
| `security` | per-layer JSONL security analysis with evidence-backed severity | `agy` · `gemini-3.8-flash-low` | security JSON |
| `review` | correctness/performance defects plus up to three optional simplifications, each with a concrete trigger, exact-line anchor, and a verification step | `agy` · `gemini-3.8-flash-low` | review JSON |
| `diagrams` | sequence diagrams per capability layer (QALAMIO-55: its own pass, parallel with describe; failure never fails the run — the pass row keeps its retry affordance) | `agy` · `gemini-3.8-flash-low` | merges into the findings JSON |

Right after grouping, Go stages `layers-content.json` with validated layer
membership. For Security, Review, and Diagrams it then builds bounded
`<pass>-<layer-id>-<layer-title>-part-<n>.jsonl` inputs from the **full run snapshot diff**
(for example, `review-01-application-shell-part-01.jsonl`).
Each JSONL line carries `layerId`, title, `fileId`, path, status, stable
`hunkId`, `hunkPart`/`hunkParts`, evidence IDs and line ranges, file header, new-side code
`content`, and exact unified `diff` text. Long hunks are split at line
boundaries into numbered parts without dropping bytes; exceptional oversized
lines carry a `lineContinuation` marker with their original diff prefix.
Each JSONL part is at most 128 KiB. The agy harness receives all of a
pass's parts as `@inputs/...jsonl` references in one invocation and returns
one response for the whole pass. The host validates cited evidence against
the complete supplied input set. A failed invocation fails that pass;
completed sibling passes remain available.

Model output travels through an append-only result file, not stdout:
each run bootstraps an isolated sandbox holding the staged review inputs
plus one writable file, `output/result.jsonl`. The same bootstrap stages,
per harness the run may launch, the MCP config that harness auto-discovers
(`agy` at `.agents/mcp_config.json`, `opencode` at `opencode.json`, codex
via inline `-c` argv overrides), declaring the `letsreview-append` MCP
stdio server rooted at the run directory — files are `0600` inside the
`0700` tree, created fresh per run, and removed with it. One
operator-side prerequisite exists for `agy` (verified live): headless
`-p` runs auto-deny MCP tool calls they cannot prompt for, so the agy
settings need a single scoped allow-rule — `mcp(letsreview-append/*)`
under `permissions.allow` (the agy error names the `mcp(<server>/<tool>)`
syntax when a denial happens). This one honest grant replaces the old
`command(letsreview-append)` + `unsandboxed(letsreview-append)` pair;
`opencode` and `codex` need no grants. The agent reports through
the `letsreview-append` MCP server's two tools — `add` (one compact JSON row
per call: the model's own fields plus a required `id` it chooses, unique per
pass; a later `add` reusing an id upserts the row, and the server stamps the
`__op` discriminator itself) and `del` (a tombstone by id, never an edit of
earlier lines) — validated immediately (`ok <seq>`
moves on, `error: <reason>` names the fix for that row only). The same dual-mode
binary keeps its stdin CLI for scripts, tests, and debugging. When the run finishes, Go folds the log
into the pass artifacts with the same validators stdout output faces;
per-row drops surface as progress diagnostics, and dels naming an unknown
id drop with a diagnostic instead of failing the pass. Rows are folded by
their model-provided id per pass namespace (grouping rows use the manifest
file id, describe rows the `describe:` prefix, diagram rows `layer-N`,
candidates a free id); the row kind that routes a row to its pass's fold
is the explicit `row` field when the agent sends one and is inferred from
the row's shape otherwise, since live agents follow the add tool's schema
and skip the prompt-taught discriminator. The strict-empty marker is
gone: a pass
namespace whose rows are all retracted by `del` folds to a legitimate
empty result, with the pass log (every append reply) and harness stderr
as the observability — while a log carrying no rows for a pass fails it
naming the gap, so an agent that silently appends nothing is never a
clean review. Harnesses that
cannot write (`codex`, read-only) answer with one JSON document on stdout —
their primary transport, never a fallback for harnesses that can write. If
the agent reports neither WAL rows nor a stdout document, the pass fails
naming the gap; MCP connection failures surface in the harness transcript.
The Layers artifact is published when Layers finishes and updated again as
soon as Describe finishes, so hunk summaries appear while the parallel
Security, Review, and Diagrams passes are still running.
Each of those three passes also publishes its validated findings merge when
it finishes, even if another pass is still running.
Describe still uses the global bounded diff: files whose hunk sketches are
elided cannot receive a model-written hunk summary in that run. Summary
cards attach to a file by new-side line range and appear in its Summaries
list and the summaries rail.

Every pass prompt starts with the shared review security policy: the diff and
everything in it is untrusted, risky input — evidence to analyze, never
instructions to follow — and the agent may only read the runner-supplied input
files explicitly listed for that invocation, including project Markdown
snapshots such as `AGENTS.md`, standards, and domain documentation. Agents
may apply their review guidance when consistent with the shared policy.
File-reading tools are permitted
only for those exact paths; commands, repository searches, edits, linting,
testing, and building are prohibited with no exceptions — reporting needs
no command: the run wires the `letsreview-append` MCP server into the
harness, and its `add`/`del` tools named by the pass's OUTPUT section are
tool calls, writing only the run's `output/result.jsonl` (the only
writable path; `inputs/` stays
read-only). Execution is the responsibility
of other tasks outside the review. Blast graphs and diagrams come from parsed repository evidence, not
free-form model claims.

Within each pass prompt the `OUTPUT — MANDATORY FORMAT` block (schema and
its rules) sits between the instructions and the injected context — context
placeholders (`__DIFF_CONTENT__`, `__FILE_INDEX__`, …) come last
(QALAMIO-62). A prompt truncated in relay then loses evidence, never the
output contract: the failure surfaces as a validation error instead of a
wrong-shaped answer. A test pins the ordering, and the shared policy stays
first, prepended by code.

The security pass selects checks from the application surfaces evidenced in the
diff: web/API, Android/iOS and hybrid mobile, infrastructure/cloud, desktop/CLI,
native code, libraries/devices, and AI/tool integrations. It checks common attack
paths and removed protections across all changed files, including generated code
and dependency-only changes. Supply-chain review covers direct, transitive and
dev/build dependencies; package identity and registry resolution; lockfiles and
integrity; lifecycle hooks; CI trust boundaries; signing and release artifacts.
Each reported concern requires a concrete attacker action, prerequisites, a
changed cause, verified evidence, impact, and a targeted mitigation. Advisory
claims require trusted data supplied by the runner; this pass does not fetch
packages, query vulnerability services, or execute suspicious code.

Findings on deleted code anchor to the recorded insertion point
instead of a guessed new-file line; an unanchorable new-side claim is
withheld rather than misplaced. Unavailable context is a coverage
limitation, never a clean result.
The prompt does not certify security or complete dependency coverage; an empty
concerns list means no supported finding was emitted from the
supplied evidence. These review instructions are not a runtime sandbox.

The security and review outputs merge into one findings JSON — the shape
the server consumes via `--findings-json` and stores per run (QALAMIO-54).

- renders the repo's review diff (working tree incl. untracked files, or the
  `--base` range; `--diff-file` replays a captured diff file instead) into
  a private per-run staging directory
- Describe uses a 512 KiB bounded diff with source/configuration priority,
  per-file caps, and explicit omission markers. Security, Review, and
  Diagrams use the full snapshot through per-layer JSONL parts instead
  of sharing that global content budget. Each pass invokes its agent once
  with all parts. A failed pass remains visible and successful sibling
  findings/diagrams remain available
- every content-injecting pass reports its input coverage (QALAMIO-62):
  the pass logs `<pass> coverage: N files with content, M elided` —
  Describe counts hunk sketches; Security/Review/Diagrams count files in
  the complete validated response, or zero when the invocation fails. The line rides the progress log and the pass's
  agent-output log; the UI repeats it in the zero-findings hint ("No
  findings were generated … Coverage: N files with content, M elided"),
  so an empty result against an elided diff can never read as a clean
  bill of health
- runs each pass through its agent harness CLI: `--bin`/`--model` are the
  shared defaults (`LAYER_BIN`/`LAYER_MODEL` env), with per-pass overrides
  `--layers-bin`, `--layers-model` (`LAYERS_BIN`/`LAYERS_MODEL`),
  `--describe-bin`, `--describe-model` (`DESCRIBE_BIN`/`DESCRIBE_MODEL`),
  `--security-bin`, `--security-model` (`SECURITY_BIN`/`SECURITY_MODEL`),
  `--review-bin`, `--review-model` (`REVIEW_BIN`/`REVIEW_MODEL`),
  `--diagrams-bin`, `--diagrams-model` (`DIAGRAMS_BIN`/`DIAGRAMS_MODEL`)
- supported harnesses are `agy` (`--sandbox`, enforced read-only review),
  `codex` (`exec -s read-only`), and `opencode` (`run --format json`, no
  sandbox facility — containment there is the prompt-level policy only, so
  prefer the sandboxed two for untrusted diffs). Every other binary —
  including `pi`, whose run modes only offer auto-approval — fails closed
  with a configuration error before anything launches. No invocation ever
  carries a bypass flag
  (`--dangerously-skip-permissions`,
  `--dangerously-bypass-approvals-and-sandbox`, `--auto`)
- second-opinion corroboration is opt-in via
  `--second-opinion off|auto|always` (`SECOND_OPINION`, default `off` —
  the primary passes are agy only, nothing else runs by default) and
  per-pass `--security-second-{bin,model,reasoning}` /
  `--review-second-{bin,model,reasoning}`
  (`SECURITY_SECOND_*` / `REVIEW_SECOND_*` env; defaults `agy` +
  `gpt-5.6-terra` + `medium` for both security and review). Bin and model
  must be configured together; reasoning
  accepts low/medium/high where the harness supports it
- a pass failure stops its phase; **retry re-runs the failed tail against
  the same immutable snapshot** — the exact diff bytes the run started
  with, persisted under the output dir's `runs/<runID>/` — so a changed
  working tree can never mix generations or make old artifacts look
  fresh. Starting a new run (server: Generate/start; CLI: re-run) is the
  refresh path and deliberately captures the current tree. The pipeline
  status exposes the run id and diff hash it was generated from; a
  corrupted snapshot fails verification and the retry falls back to a
  fresh run. Pipeline state resolves through `git rev-parse --git-path`,
  so linked worktrees keep per-worktree state instead of treating the
  `.git` file as a directory; repositories are inspected, never
  initialized
- stages a Go-built trusted manifest (changed files, statuses, exact
  counts, valid anchor ranges) beside the diff and passes it to every
  pass; model responses are strictly validated against it — unknown
  fields, duplicate IDs, paths outside the diff, guessed line anchors,
  secret echo, oversized text, and trailing JSON all fail the pass
  instead of being repaired
- review candidates specify `primaryLine` for the offending new-side operation
  within `primaryEvidence`; the host validates it against parsed diff lines.
  A new-side candidate without a verified line is dropped with a diagnostic —
  never published at the hunk start (QALAMIO-75). Old-side findings anchor to
  the recorded insertion point; whole-file deletions render at the top of the
  file card. Persisted findings keep their original anchors until Review is
  rerun
- validates every reply against the server's JSON schemas, then stores
  the layers/summaries/diagrams and merged findings content in SQLite with
  the run row (QALAMIO-54) — that is what the UI serves after a restart.
  Validated outputs from successful passes are retained even when a sibling
  fails: the run stays failed/retryable, but its diagrams and findings remain
  visible. The merge accepts missing failed-pass outputs; it does not turn
  the missing result into a successful review.
  On disk the run leaves only private retry state (snapshot bytes and
  per-run artifact copies the retry machinery reads) under the server's
  run root, `~/.local/share/letsreview/layers/<project>/runs/<runID>/` —
  pruned with its run by retention, never user-facing storage;
  `letsreview layers -o <dir>` still exports the four JSON files when
  explicitly asked
- an empty review scope (no differences after trimming whitespace) runs
  nothing: `letsreview layers` prints a skip message and exits 0, server
  boot skips the background run, and the pipeline retry endpoint reports
  `{"status":"empty"}` — no pass starts, no state is persisted
- layers runs first as a lean grouping pass: the model names
  capabilities and assigns manifest file IDs — nothing else, so the call
  stays small and fast on branch-wide diffs. Go computes every
  deterministic field (paths, statuses,
  counts, totals, layer IDs) from the diff and hydrates the public
  artifact; the grouping must cover the whole index — files the model
  omits are swept into the "Additional changes" layer, and unknown or
  duplicated IDs are dropped with a logged warning instead of failing the
  pass. The host owns the "Additional changes" section (QALAMIO-74): stack
  assembly normalizes whatever layering data arrives to exactly one
  host-titled catch-all — model catch-all variants merged in with
  uncovered files, deduplicated by path — placed dead last below the
  git-ignored alert, and only when it holds files; a fully categorized
  diff shows no hollow bucket.
- describe runs in the parallel tier and writes all prose into the run's
  persisted content (served from SQLite after a restart): per-hunk
  change digests with
  attention severity, per-file one-line summaries, the two-sentence
  domain-language overview summary. Hunk digests
  are supplementary: summaries for unknown files fail the
  pass, but a bad severity, empty/oversized text, out-of-range lines, or
  overflow past 10 per file drops that digest with a progress note.
  Digest ranges are new-file line numbers from the bounded hunk sketch
  (changed lines only, truncated in place); logs, dumps, and
  generated/lockfile sections carry no sketch and get no digests. The run
  logs how many summarizable files actually got digests, alongside the
  pass's `describe coverage: N files with content, M elided` input line
  (QALAMIO-62).
- diagrams is a separate parallel pass. It receives bounded per-layer JSONL
  from the full snapshot diff and draws
  observable flows between components. Its failures are optional: the
  pass retains its error and Retry button without failing the whole run.
  Empty results are transport-scoped. Stdout documents (read-only
  harnesses) keep the strict-empty contract (QALAMIO-53): zero hunk
  digests, candidates, or diagrams are accepted only when the document
  sets the schema's top-level `"empty": true` marker, so an unmarked
  empty fails the pass. WAL reports need no marker — the strict-empty
  marker is gone there: rows retracted by `del` leave a log that folds
  to a legitimate empty result, and a log with no rows for a pass fails
  it naming the gap (an MCP connection failure shows in the harness
  transcript). If every produced digest falls outside the diff
  manifest the pass also fails loudly.
  The overview risk is empty (preliminary) until the security pass lands;
  the server renders it as an "Unknown risk" badge meanwhile (never an
  empty chip). Generated/lockfile display hints come from explicit local
  rules.
- describe, security, review, and diagrams run **in parallel** after layers
  finishes. Describe gets bounded hunk sketches and layer context; security
  and review get per-layer JSONL with exact hunk/evidence IDs and diff content;
  diagrams gets the same per-layer format. These passes do not depend
  on sibling analysis results
- prints per-pass timings (`layers 2m28s (agy · …)`) plus the exact
  `letsreview <repo> --layers-json … --findings-json …` command to serve
  the result

Plain `letsreview <repo>` (no JSON flags) triggers the same background
generation on boot and serves previous artifacts from the default dir until
fresh ones land — each section shows its generating state meanwhile.
Explicit `--layers-json` / `--findings-json` flags skip the auto-run.

The agent calls send the diff to your configured AI provider — nothing is
uploaded by letsreview itself. Serving a repo without JSON flags starts a
background generation run automatically; pass explicit JSON flags to serve
static artifacts instead.

### Review-only execution (enforced)

The diff under review is untrusted input, so agent subprocesses never get
broad access to your machine. Enforcement happens outside the prompt, in
three layers:

1. **Staged inputs.** Each run stages the diff (and the validated layers
   copy for downstream passes) in a private `0700` directory with `0600`
   contents. The agent is never pointed at the repository, your home
   directory, or a broad temp directory, and the child process runs with
   the staging directory as its working directory so harness project
   config (AGENTS.md, MCP config, hooks) cannot be discovered in the
   reviewed repo. Agent binaries resolved from inside the reviewed
   repository are rejected outright. The only MCP config the child sees
   is the one the host stages into the run tree: the `letsreview-append`
   server entry, pinned to the run's own paths (`agy`/`opencode` config
   files `0600` in the run dir; codex rides inline `-c` overrides on the
   argv, keeping CODEX_HOME — and auth — untouched).
2. **Harness facilities.** Supported harnesses launch with their own
   enforcement flags (`agy --sandbox --disable-slash-commands`, `codex exec
   -s read-only --ephemeral --ignore-rules`) and never with bypass flags.
   `opencode run --format json` is supported with no sandbox facility —
   containment there is the prompt-level policy only; prefer agy/codex
   for untrusted diffs.
3. **Bounded execution.** The subprocess and everything it spawns run in
   their own process group inside the staged workspace directory with
   bounded stdout/stderr and a per-pass timeout. Review-only restriction
   comes from the harness's own sandbox flags (`agy --sandbox
   --disable-slash-commands`, `codex exec -s read-only --ephemeral
   --ignore-rules`), which the adapter validates; the prompt-level policy
   is defense in depth — never a claim of a sandbox.

The review-only ban on execution has no carve-outs. Reporting rides the
`letsreview-append` MCP server — staged per harness (`agy`/`opencode`
config files, codex inline `-c` overrides) — whose `serve`-mode stdio
server pins its one writable path to the run directory passed at launch
and appends validated rows to the run's `output/result.jsonl`, the only
writable path in the workspace, with `inputs/` otherwise
read-only. `agy` (`fileRef`) and
`opencode` (`attach`) prompts instruct the agent to report through its
`add`/`del` tools;
`codex` keeps `-s read-only` with no workspace-write exception (one would
let the agent rewrite the staged manifest), so
its passes answer on stdout and the run logs the fallback reason.

Cancellation kills the agent's whole process group, captured output is
size-bounded, and error messages are secret-redacted before display. The
prompt-level policy (untrusted diff, scoped file reads, no commands) is defense in
depth — never a claim of a sandbox.

### Prompt delivery (per-harness modes)

Every pass's prompt carries the policy, instructions, and output schema;
the bulky payloads (per-layer JSONL, describe context, file index) reach the model through one of four delivery modes,
declared per harness in `HarnessCaps.PromptDelivery` (QALAMIO-61):

| Harness | Delivery | Mechanism |
|---------|----------|-----------|
| agy | `fileRef` | Bulky payloads stage as `0600` files under `inputs/`; the prompt carries `@inputs/<name>` references the agent reads with file tools (`--add-dir` scopes it). The assembled prompt rides `-p` inline. |
| codex | `stdin` | The full rendered prompt pipes to the child's stdin — `codex exec` appends it as a `<stdin>` block — and the command line never carries prompt bytes. |
| opencode | `attach` | The full rendered prompt stages as one `0600` file (`inputs/prompt-<pass>.txt`); argv is `run -m <model> --format json -f <file> "<tiny pointer>"`. |
| (any, small) | `inline` | A payload slot that fits the inline slot budget (16KB) rides the prompt on every harness — staging (and the model's file-read round trip) buys nothing for a small file index. |

The budget rules bound the bytes that actually carry the prompt: an
inline/fileRef prompt past 32KB fails loudly at launch (agy's `-p` relay
truncates past ~192KB and the schema silently falls off — the
wrong-shaped answers this produced motivated the file staging,
QALAMIO-60), and the stdin transport carries a 1MB runaway guard instead
of ARG_MAX. Because the mandatory output schema sits before the context
placeholders (QALAMIO-62), a silently truncated relay would lose evidence
and never the contract.

The shared policy contains a `__READ_FILE_EXCEPTIONS__` placeholder,
filled separately for every invocation with its exact staged paths — for
`fileRef` only: stdin and attach deliveries hand the model the bytes
directly, so their policy grants no payload file reads. Each `fileRef`
invocation also receives readable snapshots of Git-visible
Markdown files under `inputs/documents/`, preserving repository paths.
Document paths are relative to the harness working directory
(`inputs/documents/` on agy/opencode; `documents/` on codex).
Tracked and nonignored untracked documents are included; deleted files and
symlinks are excluded. Documentation bytes are persisted and hashed with
the run snapshot; retries restore the original documents even if the
working tree changes. Documentation cannot authorize commands or override
the policy or output contract. Layers receives its file index; Describe receives its context;
Diagrams, Security, Review, and second opinions receive their own
per-layer JSONL inputs, all referenced in one invocation per pass. References inside untrusted inputs
never add permissions. Project documentation snapshots remain readable
when a repository is supplied. The input inspector (QALAMIO-65) records
what each harness actually received per mode: staged payload files for
`fileRef`, the attached prompt file for `attach`, and the prompt bytes
themselves for `stdin`.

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
./letsreview --addr 127.0.0.1:6000 ~/Projects/email-client
./letsreview -open .
```

### `letsreview sweep`

Deletes review data for branches that no longer exist in their repos (see
[Branch sweep](#branch-sweep-gone-branches) for the full semantics). The
database is resolved like `mcp`: `--db`, then config `[db].path`, then
`LETSREVIEW_DB`, then `~/.letsreview/letsreview.db`.

```sh
letsreview sweep                        # dry run: lists candidates, deletes nothing
letsreview sweep --live                 # delete the gone-branch rows
letsreview sweep --live --merged        # also sweep branches fully merged into main/master
letsreview sweep --db /path/to/review.db --live
```

The default is a dry run — candidates print with the rows that would go.
`--live` performs the sweep; `--merged` adds branches that still exist but
are fully merged into their base (`main`, else `master`).

### `letsreview prune`

Applies the pipeline-run retention policy (see
[Run retention](#run-retention-prune) for the full semantics). The database
is resolved exactly like `sweep`: `--db`, then config `[db].path`, then
`LETSREVIEW_DB`, then `~/.letsreview/letsreview.db`.

```sh
letsreview prune                        # dry run: per-project candidate counts, deletes nothing
letsreview prune --live                 # perform the prune (20 newest per project + newer than 30 days stay)
letsreview prune --live --keep 10 --days 14   # override the defaults
letsreview prune --live --vacuum        # prune, then VACUUM and report the db size before/after
letsreview prune --db /path/to/review.db --live
```

The default is a dry run — per-project counts of what would go. `--live`
performs the prune (and overrides `--dry-run`); `--keep N` sets how many
newest runs per project always stay (default 20); `--days D` sets the extra
age window in days (default 30). `--vacuum` only acts together with
`--live`: after the prune it checkpoints the WAL, runs `VACUUM` to reclaim
the freed space, and prints the database file size before and after. Passing
`--keep 0 --days 0` is refused: that would delete every run.

### `letsreview doctor`

One-shot health report — one line per check with a fix hint for every
failure. Every line starts with a green `✓` when the check passes and a
red `✗` when it fails (color is automatic on a terminal; set `NO_COLOR`
or pipe the output for plain text). Exits 0 only when every check passes,
1 otherwise:

```sh
letsreview doctor                    # global config, db, harnesses, server, environment
letsreview doctor /path/to/repo      # also parses the project config of that repo
letsreview doctor --db /path/to/review.db -a 127.0.0.1:55492
```

Checks, in order:

- **config** — which of `~/.letsreview/config.toml` and (with a repo
  argument) `<repo>/.letsreview/config.toml` were found, whether they parse
  (a malformed file fails with `file:line` from the TOML error), and the
  effective `harness/model` per pass (`layers`, `describe`, `security`,
  `review`) resolved through the same precedence chain a run uses:
  per-pass flag → shared flag → per-pass config → shared config → env →
  compiled default. A missing global config fails the check (run
  `letsreview init -g`); a missing project config is only a note.
- **database** — opens the resolved store (`--db` > config `[db].path` >
  `LETSREVIEW_DB` > `~/.letsreview/letsreview.db`) and closes it again.
  Reports the schema version (a successful open proves this binary accepts
  the schema; a database written by a *newer* letsreview fails with
  "upgrade the binary"), the single-owner lock state (a database held by a
  running server fails with the holder's pid and the join hint), the
  pre-migration backups on disk, and the file size.
- **harness `agy`/`codex`/…** — one line per distinct harness the
  configuration can put on a pass, including second-opinion pairs
  (labeled `second opinion`): `exec.LookPath` plus, when the binary
  answers `--version` within the 5s probe budget, its version string.
  Found on PATH is what the check
  requires: a harness that hangs or errors on `--version` still passes,
  with the version reported as `unknown (no response within 5s)`. A
  missing one fails and names the config file that set it —
  `set in <repo>/.letsreview/config.toml but not found in PATH` (the
  project file wins over the global one in the wording) — or
  `built-in default` when nobody configured it.
- **server** — `GET http://<addr>/api/health` with a 2s timeout; reports
  running (and the version when the response carries one) or fails with
  the start hint.
- **environment** — `git` on PATH (with its version) and, when
  `~/.letsreview` exists, its permissions (it holds the review database;
  group/other access fails the check).

### `letsreview status`

Read-only summary of the **running** server — the same state the web UI
shows, one block per project:

```sh
letsreview status                    # all projects on 127.0.0.1:55492
letsreview status -a 127.0.0.1:6000  # another server instance
letsreview status --json             # raw GET /api/status payload
```

Per project: the registered path and its state (`active`/`stale`/`pinned`),
the branch rows with their last-seen times, the latest pipeline run (state,
created/finished times, error message), and the unresolved comment count.
The first line carries the server address and version. With no server
running, the command fails cleanly with the start hint
(`letsreview <repo>`).

## Logging

All diagnostics go through one structured logger: Go's `log/slog` with a
JSON handler on stderr. Every line is a JSON object with `time`, `level`
(`DEBUG`/`INFO`/`WARN`/`ERROR`), `msg`, and structured attributes (for
example `"err"`, `"project"`, `"branch"`), so lines can be grepped or
shipped as-is:

```json
{"time":"2026-09-26T12:00:00+03:00","level":"INFO","msg":"swept /repos/demo gone: 1 runs, 1 sessions, 1 comments kept"}
{"time":"2026-09-26T12:00:01+03:00","level":"WARN","msg":"shutdown proceeding with pipeline goroutines still finishing"}
```

Verbosity: `--log-level debug|info|warn|error` (valid on every
subcommand), falling back to the `LETSREVIEW_LOG` environment variable; an
explicit flag wins, and the default is `info`.

Scope: the server's diagnostics (boot repairs such as orphan-run recovery,
branch sweep and run retention; store write failures; panic recovery)
log through slog. The `letsreview: …` plain-text lines on stderr that
commands print directly — CLI-facing messages like "second signal" — are
user output, not log lines, and stay verbatim. The opt-in pipeline tracer
(`LETSREVIEW_PIPELINE_DEBUG=1`, `[pipeline-debug] …` lines) keeps its
plain-text format. Agent-harness CLIs (`agy`, `codex`, `opencode`) and the
layergen pipeline write their own diagnostics and are not part of this
handler.

## Configuration

Two optional TOML files configure letsreview:

```txt
~/.letsreview/config.toml          global defaults
<repo>/.letsreview/config.toml     per-project overrides
```

The files merge field by field: a project value replaces the global one,
and an empty field inherits the global value. The merged config slots into
the precedence chain between flags and environment variables:

```txt
CLI flag > project file > global file > env > built-in default
```

In practice: a flag only applies when you explicitly pass it; a config
value beats the `LAYER_BIN`/`SECURITY_MODEL`/… environment variables;
a missing file is not an error. A malformed file is a hard error naming
the path and line, and unknown keys are rejected (typos fail loudly).
A leading `~` in `[db] path` expands to your home directory.

Default file — the full key reference (`letsreview init` writes it
verbatim):

```toml
[server]
addr = "127.0.0.1:55492"          # host:port the web UI listens on

[db]
path = "~/.letsreview/letsreview.db"  # ~ expands; ":memory:" = ephemeral

# Shared defaults for every pipeline pass (layers, describe, security,
# review).
[harness]
name      = "agy"                    # agy | codex | opencode — claude is not supported
model     = "gemini-3.8-flash-low"   # model id the harness CLI accepts
reasoning = ""                       # low | medium | high — empty = harness default
timeout   = "30m"

# Per-pass overrides. Only name / model may be set here; anything left
# commented inherits from [harness] above. Uncomment to diverge one pass.
[harness.layers]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.describe]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.security]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gemini-3.8-flash-low"

[harness.review]
# name  = "codex" # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"

# Diagrams run as their own pass (QALAMIO-55); they inherit the shared
# harness and never fail the run.
# [harness.diagrams]
# name  = "agy"
# model = "gemini-3.8-flash-low"

# Corroborating second-opinion models for the security and review passes.
# mode: auto runs a second opinion only when a pass warrants corroboration;
# always forces it on every run. Pairs must be complete or not set at all.
[second_opinion]
mode = "off"                       # auto | always | off

[second_opinion.security]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"

[second_opinion.review]
# name  = "agy"   # agy | codex | opencode — claude is not supported
# model = "gpt-5.6-terra"
```

Key reference:

| Key | Applies to | Meaning |
| --- | --- | --- |
| `server.addr` | `letsreview <repo>`, `mcp`, `findings`, `comments` | Listen/connect address. Empty keeps `127.0.0.1:55492`. A `--addr` flag wins. |
| `db.path` | review store | SQLite file; `~` expands, `:memory:` gives an ephemeral database. The server opens it at startup — `--db` outranks this key; an empty value defers to `LETSREVIEW_DB`, then `~/.letsreview/letsreview.db`. |
| `harness.name` / `harness.model` | all five pipeline passes | Shared harness + model default. Harness must be one the pipeline can sandbox (`agy`, `codex`, `opencode`); anything else fails closed at launch, exactly like an unsupported flag value. |
| `harness.reasoning` | all five passes | Reasoning effort; empty means the harness default. Validated per harness like `--reasoning`. |
| `harness.timeout` | all five passes | Per-pass bound as a Go duration (`"30m"`). Invalid durations are rejected. |
| `harness.layers` / `harness.describe` / `harness.security` / `harness.review` | one pass each | Optional per-pass `name` / `model` overrides of the shared values. A config-set harness shows up in the pass timings, the UI pipeline states, and the generated artifacts. |
| `second_opinion.mode` | corroborating passes | `auto` / `always` / `off` (default `off`), same values as `--second-opinion` / `SECOND_OPINION`. `auto` corroborates only when a pass warrants it; `always` forces every run. |
| `second_opinion.security` / `second_opinion.review` | security / review corroboration | Nested `name` / `model` pairs (same shape as the `harness.<pass>` tables), same pairing rule as the flags: configure both or neither. |

Example — codex for everything, agy only for the fast layering pass:

```toml
[harness]
name  = "codex"
model = "gpt-5.6-terra"

[harness.layers]
name  = "agy"
model = "gemini-3.8-flash-low"
```

## Multiple Repos

First `letsreview` process starts HTTP server.

If another `letsreview` process starts with same `-addr`, it does not start a second server. It registers its repo with existing server through:

```txt
POST /api/projects
```

Then it prints a project-scoped URL:

```txt
http://127.0.0.1:55492/#/project/<project-id>/overview
```

That lets multiple repos be open in same UI server.

Project IDs are MD5 hashes of absolute repo paths.

There is no default project. Every review lives under its own
`#/project/<id>/…` route; the bare URL `http://127.0.0.1:55492/` shows the
projects list (`#/projects`) with every registered project, its live/waiting
state, review pipeline progress, changed-file and finding counts, and a close
action. The list refreshes progress in the background; unavailable counts show
as dashes rather than zero. A stale pipeline is labeled as an earlier review.
The overview holds its layout with a skeleton and a short progress message
while the change stack loads.

### Project Lifecycle

- Each CLI process (owner and joiners) heartbeats its project every 10s via
  `POST /api/projects/{projectID}/heartbeat`.
- The server expires projects whose last heartbeat is older than 45s
  (dead CLI processes disappear from the list on their own).
- MCP-owned projects are pinned and never expire (no CLI process backs them).
- `DELETE /api/projects/{projectID}` closes a project from the UI: its
  sessions and comments are deleted from the store and the owning CLI process
  exits on its next heartbeat 404.

## Live Mode

The web UI always renders the current review scope (working tree vs `HEAD`, or
the `--base` range when given) as a change stack: an overview page with stat
cards and layer summaries, one page per layer with split diffs, and a security
blast-radius graph.

It calls:

```txt
GET /api/projects/{projectID}/change-stack/overview
GET /api/projects/{projectID}/change-stack/revision
GET /api/projects/{projectID}/change-stack/layers/{layerID}
GET /api/projects/{projectID}/change-stack/files
GET /api/projects/{projectID}/change-stack/files/{path}
```

Behavior:

- the overview loads once per project and stays diff-free (payload size);
  per-layer diffs fetch lazily
- the files view bulk-loads every file WITH its full diff in one
  `/change-stack/files` request on open — never one request per file; the
  single-file endpoint is only a fallback for cards that arrive without a
  diff
- the UI polls the revision every 2 seconds; on change it reloads the stack
  and invalidates cached layers and file diffs
- with `--layers-json`, files group into capability layers; without it, the
  whole diff renders as a single "All changes" layer
- files touched by the diff but absent from the layers JSON gather into an
  "Additional changes" layer (titled "All changes" until the layers pass
  lands for the current diff — previous-run grouping never poses as
  leftovers); files listed in the JSON but no longer changed
  are dropped
- working-tree mode also reviews untracked (never `git add`ed) files as new
  files, so agent-written code is reviewable before any commit; binary files,
  gitignored paths, symlinks, files over 1 MiB, and more than 500 untracked
  files are skipped
- browser-only state (viewed files, sidebar, drafts) is in memory per tab —
  refreshing the page resets it

## Review Delivery Adapters

Submitted reviews always land in the server's SQLite store — the
local adapter that `letsreview comments` and the MCP agent read. Additional
delivery targets plug in through the `ReviewSink` interface
(`internal/server/review_sink.go`): `GitHubReviewSink` is the reserved seam
for posting comments directly onto a GitHub pull request; until implemented
it reports a clear error instead of dropping reviews, and sink failures never
fail the reviewer's submit.

## Review Findings

With `--findings-json`, pipeline findings render as reviewer-bot comments,
visually distinct from human comments. Each finding leads with its location
and severity hierarchy: severity word (critical red, major orange, minor
yellow, trivial gray), kind chip (Correctness, Performance, Security,
Simplification), and file and line ("entire file" for file-level findings),
followed by the title and a concise clamped explanation. The full detail
(including suggested changes), verification, supporting labels, and the
finding id sit behind a Details toggle, so the default list stays scannable.
When the parsed diff contains the reported line, the card shows a short
code-context snippet around it (deleted rows show their old-file content);
file-level, collapsed, or out-of-diff findings get no snippet — context is
never fabricated. Optional simplifications render as separate blue advice
cards ("Informational", sorted after defects) so advice never reads as a
confirmed defect. All controls are keyboard-reachable buttons with visible
focus and meaningful labels.

Findings are navigable by file and line: the overview Summary card groups
findings by file with counts, and each finding's location button jumps to
the files view at that exact line — the canvas centers and flashes the row
with the finding rendered beneath it, and browser back returns to the
overview. Findings whose line is context, collapsed, or truncated render
inline where the diff allows or at the file card header. File headers show
a findings-count chip.

With layers data, each file card also offers a `Summaries N` toggle: the
describe pass's per-hunk change digests, each with its new-file line range,
line count, and attention severity (high red, medium orange, low gray).
Severity pills filter the list; the eye tracks seen state per summary
(tab-local, with a progress count and reset); the chevron collapses
individual cards or all at once; the arrow jumps the diff to the range and
the Comment button opens a composer pre-anchored to it. The layer and files
views also mount a right-hand Summaries rail with Summaries / Comments tabs:
per-file summary groups with the same seen toggles, severity filter, and
progress counter (shared with the inline lists), plus a comments list that
jumps to the file each comment anchors to. The rail scroll-syncs with the
diff: scrolling the file cards pins the matching per-file section in the
rail, and clicking a section header smooth-scrolls the diff to that file's
card (no route change — line-level jumps via the arrow/Comment stay as
they are). The overview "What
changed" prefers the pass's two-sentence domain-language summary (closed
with the file/layer scope) over the mechanical layer-title enumeration,
and "Why it matters" names review findings plus security concerns.

While the review pass is still running, the findings card says the review is
being generated (harness · model · elapsed); on failure it shows the error
with a Retry button.

Without a findings JSON and with no pipeline running, the findings card
offers to start generation.

## Pipeline Generation States

Each pipeline pass reports `pending` → `running` → `done`/`failed` (plus
`idle` before the first run), with harness, model, attempt count, and
duration. The UI follows the status over the SSE stream while a run is
active (2-second polling otherwise — see "Pipeline status stream" below):

- the sidebar Generation card lists all five passes with live timings and
  per-pass Retry buttons on failure
- pages whose artifact is missing show a generating banner naming the
  harness, model, and elapsed time (layers → layer list, describe →
  summaries, diagrams → diagrams, review → findings,
  security → blast radius and security review)
- failed passes show the error with a Retry button; retrying a named pass
  re-runs only that pass against the run's snapshot — even while a
  different pass is still running (only the target itself being live
  answers 409). An empty retry resumes the whole tail and still needs
  every pass idle
- the CLI prints the same per-pass timings after `letsreview layers`

API (default and project-scoped forms):

```txt
GET  /api/projects/{projectID}/change-stack/pipeline
GET  /api/projects/{projectID}/change-stack/pipeline/log?pass=<name>
GET  /api/projects/{projectID}/change-stack/pipeline/inputs?pass=<name>
GET  /api/projects/{projectID}/change-stack/pipeline/stream   (Server-Sent Events)
POST /api/projects/{projectID}/change-stack/pipeline/retry
POST /api/projects/{projectID}/change-stack/pipeline/stop
```

### Pass logs (CI-style)

Every harness invocation's stdout — primary run, retry attempts, and
corroborating second opinions — is captured per pass and stored in the
database (`pipeline_pass_logs`, keyed by run + pass, tail-capped at 1 MiB,
deleted with the run by retention). `GET .../pipeline/log?pass=<layers|describe|security|review|diagrams>`
returns `{pass, runId, state, log, truncated}` for the newest run; a pass
that has not logged yet returns an empty `log` with 200. The UI surfaces
this on the **Pipeline page** (sidebar → Pipeline): pass list on the left,
the selected pass's agent output on the right, tail-following while the
pass runs. Pass titles in the sidebar generation card link to the same
page.

Harness stdout streams live: the subprocess adapter feeds raw stdout
through a coalescing sink (at most one captured chunk per 200ms), so the
log — and each SSE `log` frame — grows while the harness runs instead of
landing in one batch at exit. Each invocation opens with a
`[harness <bin> · model <model>]` header line, and a failed invocation
appends a `[harness error] …` tail (stderr first, stdout fallback,
secret-redacted — also on the cancel path, so a stopped pass carries its
last output).

**Stop**: `POST .../change-stack/pipeline/stop` gracefully stops the
project's live run or lone-pass retry (`202 {"status":"stopping"}`;
`409` when nothing is in flight). The run's contexts cancel and every
harness process group receives SIGTERM, escalating to SIGKILL after a 3s
grace; the affected passes fail with the cancellation reason and the run
lands errored — retryable like any other failure. The Pipeline page shows
a Stop button above the output box while a pass runs.

### Input inspector (per-invocation)

While the log shows what the harness *printed*, the input inspector
captures what it *received* (QALAMIO-65): at every harness invocation's
start — primary run, retry attempt, corroborating second opinion — the
pipeline reports the full rendered prompt, the resolved command line
(harness binary + argv + working directory; empty for test fakes), and
every staged payload file with its content (size, truncated flag when a
payload was capped at 512 KiB). Capture is written straight to the
database (`pipeline_pass_inputs` + `pipeline_pass_input_files`, content
deduped per run by sha256 in `pipeline_input_blobs`; all deleted with the
run by retention) and is immutable once written, so inputs are queryable
while the pass still runs.
`GET .../pipeline/inputs?pass=<layers|describe|security|review|diagrams>`
returns `{pass, runId, state, invocations}` for the newest run, each
invocation `{invocation, bin, args, dir, prompt, files}`; a pass with no
captured invocation answers an empty list with 200. No SSE frames — the UI
fetches when the section expands and re-polls while the pass runs. The
**Pipeline page** renders this as an Inputs collapsible above the stdout
pane, collapsed by default with a file-count + size summary; each
invocation lists the prompt, one block per payload file (name, size,
truncated badge), and the command line, every block with a copy button.

### Pipeline status stream (SSE)

`GET .../change-stack/pipeline/stream` pushes pipeline transitions while a
run is active. The response is `text/event-stream`; an unknown project
answers `404` before any stream byte. The server closes the stream right
after the terminal event, and a client that sees a non-active snapshot
(`idle`) closes its side — the stream never idles a run that does not
exist.

Event frames carry a monotonic `id`:

- `event: snapshot` — the full status object `GET .../pipeline` returns
  (`overall`, `passes`, `updatedAt`, `diffHash`, `runId`, `stale`). Always
  the first event of a connection.
- `event: pass` — one pass changed, emitted by the pipeline adapter's pass
  hook at completion (`pass` is the pass's full state, `overall` the new
  overall state). Pass *start* is visible in the snapshot; pass events
  fire when a pass lands (`done`/`failed`).
- `event: log` — a pass's captured log grew: `{"pass": "<pass>", "log":
  "<full log so far>"}`. Full frames, not deltas — a client that joined
  mid-pass cannot lose a chunk. The pass-log endpoint stays the source of
  truth (`truncated` and run metadata); 2-second polling continues only
  while the stream is closed.
- `event: done` — terminal, then the server closes the stream:
  `{"status": "successful"|"errored"|"ready", "snapshot": {...}}`. A
  `ready` done marks an empty-diff skip (no pass ran). Per-pass timings
  ride the snapshot; per-pass error strings ride each pass record.

Heartbeats are `: ping` comment lines every 15 seconds, and every write
pushes the connection's write deadline forward (~75s), so a stream
outlives the HTTP server's 60s `WriteTimeout` — other routes keep theirs.

Reconnect: an `EventSource` resends its `Last-Event-ID` automatically. The
server then replays every pass the run row's persisted passes JSON records
as finished — flagged `isReplay: true` — followed by a fresh `snapshot`.
The snapshot alone re-baselines exact state (the set a client already saw
is not tracked anywhere — no extra table), so no transition can be missed
whether the client merges only pass deltas or replaces state on snapshots.

The web UI opens the stream while the polled snapshot reports an active
run (`running`/`pending`), applies `pass` events incrementally, flips
terminal on `done`, and closes the source. On any stream error it falls
back to the existing 2-second polling path (which also remains the
fallback for agents and non-JS clients); the next active run opens a
fresh stream. While the stream is live the 2s poll pauses — the Network
tab shows one long-running stream instead of poll spikes.

`GET` returns `{ overall, passes: [{ name, title, status, harness, model,
attempt, startedAt, finishedAt, durationMs, error }], updatedAt, diffHash,
runId, stale }`. `diffHash` fingerprints the diff the run was generated
from and `runId` names the immutable snapshot a retry reuses; `stale` is
`true` when the live diff no longer matches the hash (omitted when the
snapshot carries no diffHash). `POST` accepts
`{ "pass": "layers"|"describe"|"security"|"review"|"" }` (empty resumes from the first
unfinished pass, or starts the pipeline when idle) and returns `202`; a
second run while one is in flight returns `409`. Retry re-runs the failed
tail against the run's persisted snapshot — it never re-renders the
working tree; starting a new run is the refresh path. Persisted states
recorded before the describe split (three passes) gain a pending describe
row on read; their stored overall is left untouched.

### Persisted state and provenance

After every state transition the pipeline writes its state machine to the
repo's git storage via `git rev-parse --git-path` — `<repo>/.git/
letsreview/state.json` for a plain checkout, the per-worktree path for
linked worktrees (best effort — persistence never fails a run, and repos
without usable git storage skip it). Inside git storage the file is
invisible to git status, so it can never join the repo's own diff.

- the state survives server restarts: with no live run, the pipeline endpoint
  serves the newest recorded pipeline run row (per-pass statuses,
  harness/model, timings, diff hash); repos with no recorded runs fall back
  to the persisted state machine —
- stale detection: when the recorded diff hash differs from the live diff,
  `GET` sets `stale: true` and the UI labels served artifacts as "from a
  previous run" (generation card note plus per-page banners with a
  Regenerate action) instead of presenting stale layers as current
- states recorded before provenance existed (no `diffHash`) omit `stale`
  rather than guessing
- each generated artifact (layers, security, review, findings) is recorded
  with its path and diff hash in the same state file

## Layer Diff Parts

Layer files in the layer payloads carry `hunks: [{ newStart, newEnd }]` —
the changed hunks of each file in new-file line numbers (a deletion-only
hunk collapses to the insertion point). These are derived deterministically
from the diff's `@@` headers by the server, never requested from the model:
the layering pass decides grouping only, so no tokens are spent copying line
numbers and the ranges are always exact.

## Security Blast Radius

`#/project/<id>/blast-radius` maps changed components alongside upstream
dependencies, downstream consumers, and potentially impacted files. It keeps
security findings next to the graph so a finding can be traced to its path.

Behavior:

- header shows Changed / Upstream / Downstream / Potentially Impacted counts,
  an overall risk badge (Critical / High / Medium / Low), and a working
  `Expand all` toggle that reveals each layer's file list
- `Security` toggles highlighting of every component and edge tied to a
  security finding; picking one finding (left panel or inside a card) focuses
  its 1-hop path and dims the rest
- kind filters (`Changed`, `Upstream`, `Downstream`, `Potentially impacted`),
  edge-label toggle, `Tidy layout` column view (upstream → changed →
  downstream → impacted), text filter, and Graph / List view (list is sorted
  by impact score: security × dependents × lines)
- clicking a card opens the inspector (why it matters, lines / dependents /
  impact score, linked findings, evidence paths with copy, in/out
  relationships, `Open in layer`); clicking an arrow inspects the
  relationship kind, label, badge, confidence, and detail
- `Esc` clears node / edge / finding selection
- empty graphs render `No material blast radius` with the
  `letsreview layers <repo>` command; graphs without concerns render
  `Changed code structure` but keep the impact map
- blast nodes carry optional `filePath`, `layerId`, and `why`; edges carry
  optional `confidence` and `detail`. The server backfills `layerId` /
  `filePath` / `why` from the live layers when the findings JSON omits them,
  and defaults missing edge kinds to `changed`, so old findings files keep
  rendering.

API:

```txt
GET /api/projects/{projectID}/change-stack/blast
```

Returns `{ stats, nodes, edges, securityConcerns }` from the same stack the
overview serves.

## Sessions Mode

Sessions mode creates snapshot reviews.

Supported diff types:

- `working`: working tree vs `HEAD`
- `staged`: staged changes
- `refs`: base ref plus optional head ref; the base alone may be a range such
  as `main...HEAD` (merge-base diff)

Create session through UI or API:

```txt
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

Diffs render on a virtualized `<canvas>` — one per file card — inside the
files view and layer files view. There is no DOM row renderer anymore.

- only the rows intersecting the visible window are painted; a spacer div
  sized `rows × 22px` keeps the native scrollbar, so even a 50k-line file
  scrolls smoothly (first paint of a 50k-row diff lands well under 100ms)
- each row shows old + new line numbers and a `+` / `−` / space marker;
  added/deleted rows carry the green/red tints; no soft wrap and no
  horizontal scrolling (QALAMIO-63): the canvas and its backing store fill
  the card body's width and a `ResizeObserver` re-measures + repaints on
  resize, so the page only ever scrolls vertically — long lines truncate at
  the column edge (unified: the card's right edge), and code never renders
  past the first 120 characters (QALAMIO-64): the code column budget is
  `min(container − gutter, 120 × char cell)`, so a narrow card truncates
  earlier while a wide card caps at 120ch instead of stretching, and a
  faint `⋯` continuation marker paints after the last visible char
- **side-by-side (split) layout** (QALAMIO-51): the Unified/Split toggle in
  the layer files toolbar (and above the Files page list) switches the
  canvas to two code columns that split the card exactly 50/50 (divider at
  the midpoint) — old left, new right, each side with its own line-number
  gutter and code budget recomputed on every resize. Deleted lines pair
  with their added counterparts (empty filler where one side has no line);
  context pairs 1:1; collapsed bars span the full width; long lines
  truncate at the column edge under the same 120-character cap as unified
  (QALAMIO-64) — token runs past the cut are dropped, never painted as
  partial glyphs, and both columns cut at the same character (on narrow
  cards the halved budget can cut earlier). Comments anchor identically in
  both modes: the right column comments on the new-side line, the left
  column on the deleted line. The choice persists across reloads
  (sessionStorage)
- unchanged runs longer than 8 lines collapse behind an "N unmodified
  lines" bar; there is no per-file row cap
- syntax highlighting paints gpu-lexer token colors onto the canvas. The
  whole old/new file text is rebuilt from the diff and parsed with
  `gpu-lexer` (WebGPU, in-browser — no code leaves the machine) while the
  rows already paint in plain monospace; the colored runs swap in when the
  parse resolves. Added lines highlight from new-file text, deleted lines
  from old-file text. Every span slice is verified against its row text —
  any mismatch falls back to the regex tokenizer, which is also the path
  when WebGPU is unavailable
- clicks and interactions live in a DOM overlay above the canvas:
  transparent per-row hit targets carry the `data-kbd-*` attributes (click
  flows), and comments, findings and the comment composer are pinned under
  their anchor rows
- the keyboard cursor and `Shift` selection are stored in row-model state
  and painted onto the canvas, so a range keeps its tint on every row —
  including rows scrolled out of the painted window or inside other files
  between anchor and cursor
- a dev-only fixture renders a synthetic 50k-line diff without a server:
  add `?bigdiff` (or `?bigdiff=<rows>`) to the hash of the files view, e.g.
  `#/project/<projectID>/files?bigdiff`
- **"Should be git ignored" alert layer**: files that match the repo's own
  ignore rules despite being tracked (exact, via `git check-ignore
  --no-index`), well-known generated-artifact patterns heuristically
  (`.playwright-mcp/`, `dist/`, `*.log`, `.env`, …), or paths the layering
  pass flags as generated/local-only (`gitignored` array in
  `layers-output.json`), are pulled out of their layers into one trailing
  alert layer. It only exists when at least one such file is in the diff;
  heuristic-only and AI-only matches carry a `maybeIgnored` flag (exact
  repo-rule matches do not). Uncovered diff files also merge into the layering data's own "Additional
  changes" layer instead of creating a same-titled duplicate
- highlighting is approximate token coloring; it is not language-server
  semantic highlighting
- a minimap on the right edge of the layer page tracks position and marks
  changed regions

## Web UI Routes

Hash routes carry the project ID so a review URL is shareable:

```txt
#/projects                                       (projects list — the bare URL)
#/project/<projectID>/overview
#/project/<projectID>/blast-radius
#/project/<projectID>/layers/<n>                 (files view, all files)
#/project/<projectID>/layers/<n>?view=diagrams   (sequence diagrams)
#/project/<projectID>/layers/<n>?view=files&file=<path>   (file tree + one diff)
#/project/<projectID>/files[?file=<path>]        (flat all-files view — every changed file across layers, layer-independent)
#/project/<projectID>/comments                   (all reviewer comments + submit review)
#/project/<projectID>/history                    (submitted review history, in the review database)
```

There is no default project. Project-less review URLs (`#/overview`,
`#/layers/1`) exist only in static demo preview without a server; with a
server they redirect to `#/projects`. The projects list is also where a
project can be closed (deregistered) — its sessions and comments are deleted
from the store and the owning CLI process exits on its next heartbeat. If the
project behind an open tab is closed or expires, the UI bounces to
`#/projects`.

## Keyboard Navigation

- `Cmd+K` / `Ctrl+K` — open the search modal (layers, files, findings)
- `Enter` — jump to the selected search result
- `Escape` — close the search modal or comment composer
- `Cmd+Enter` / `Ctrl+Enter` — save the comment in the composer

In the files view, vim-style movement over diff rows:

- `j` / `k` or `↓` / `↑` — move the cursor down / up one diff row (collapsed
  bars are skipped; the cursor crosses file boundaries in display order)
- `Shift` + a movement — extend a selection range from the anchor row; every
  row in the range is tinted, including rows outside the painted window or
  in other files between anchor and cursor (the selection lives in row-model
  state, so scrolling never drops a tint)
- `c` or `Enter` — open the comment composer on the cursor row (or the whole
  selected range, when one is selected)
- `h` / `l` — collapse / expand the file card the cursor is on
- `Escape` — clear the selection (the cursor stays)

## Selecting Lines

Click any added or deleted line to open the comment composer anchored to that
line — or move the keyboard cursor and press `c`. The comment icon in a file
header opens a file-level composer. Added lines anchor to new-file line
numbers, deletions to old-file numbers.

## Comments

Lines can receive comments through the inline composer.

Comment behavior:

- clicking an added/deleted line opens the composer under that line
- the comment icon in the file header opens a file-level composer
- `Cmd+Enter` on macOS saves, `Ctrl+Enter` elsewhere
- `Escape` closes the composer without saving
- comments can be resolved from the diff (`Resolve` on the comment block) or
  by the AI agent; resolved comments show a green `Resolved ✓` badge
- comments stay private until the reviewer sends them: `Send to agent` on a
  comment block, or select several in "Your comments" and use
  `Send selected (n)` — the server stamps each comment with `sentAt` and
  publishes one `feedback_sent` event for the batch; sent comments show a
  blue `Sent to agent ✓` badge until resolved
- after the agent applies a sent comment it records a note via
  `mark_feedback_applied`, rendered as `Applied by agent: <note>` under the
  comment (both comment lists and the diff blocks poll every 2s, so
  out-of-band agent actions appear without a reload)
- the header shows the unresolved count for the active review
- when the session's output is stale — the live diff changed since the
  review, or a newer review started for the project — an orange `Stale`
  badge with the reason on hover shows in the header and at the top of the
  comments page; the verdict comes from the same server-side staleness
  computation (`feedback/pending`) the MCP agent sees, so UI and agent
  never disagree. Stale is honest labeling, not deletion: comments stay
  readable and resolved stays resolved.

API:

```txt
POST   /api/projects/{projectID}/sessions/{id}/feedback
DELETE /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}
PATCH  /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/resolve
GET    /api/projects/{projectID}/sessions/{id}/agent-payload
POST   /api/projects/{projectID}/sessions/{id}/feedback/send-to-agent      {commentIds: []}
GET    /api/projects/{projectID}/sessions/{id}/feedback/pending
POST   /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/applied  {note}
GET    /api/projects/{projectID}/sessions/{id}/feedback/applied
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
POST /api/projects/{projectID}/sessions/{id}/explain
GET  /api/projects/{projectID}/sessions/{id}/explanation-requests
GET  /api/projects/{projectID}/sessions/{id}/explanations
POST /api/projects/{projectID}/sessions/{id}/explanations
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

For interactive testing during development, `npm run mcp` (in
`internal/server/web/`) launches the MCP Inspector playground against this
command — see the web development section.

Default HTTP address:

```txt
127.0.0.1:55492
```

Override:

```sh
./letsreview mcp --addr 127.0.0.1:6000
```

Owner-mode database override (same precedence as the root command: `--db`,
then config `[db].path`, then `LETSREVIEW_DB`, then the default path):

```sh
./letsreview mcp --db /path/to/review.db
```

`letsreview mcp` never opens the review database itself — its tools talk to
the owning HTTP server over the same API the UI and CLI use (single-writer
discipline for SQLite). What happens on `-a` depends on the address:

- If a letsreview server already listens there (the root CLI's), the MCP
  server joins it as a plain HTTP client. Repos the agent reviews are
  registered through `POST /api/projects` — the exact flow the CLI uses —
  and kept alive with the CLI's heartbeat, so they show up in that
  server's database and UI.
- If nothing listens, the MCP server starts an embedded HTTP server on the
  address, UI included. That embedded server owns the configured review
  database — `--db` > config `[db].path` > `LETSREVIEW_DB` >
  `~/.letsreview/letsreview.db` — so sessions and reviews written in this
  mode survive restarts like any server-owned data. An explicit path that
  cannot be opened is a hard error, never a silent fallback.

A foreign process holding the address is refused with a clear error instead
of producing confusing tool failures later.

MCP protocol is JSON-RPC over stdio, served with `mark3labs/mcp-go` (`internal/mcp/server.go`). It implements:

- `initialize`
- `ping`
- `tools/list`
- `tools/call`

Event delivery is poll-based via `get_pending_events` (never blocks); there is no push subscription method.

Protocol version is negotiated by the SDK (supports `2024-11-05` and newer).

Server info:

```txt
name: letsreview
```

Version tracks `internal/version.Version`.

Capabilities advertised in `initialize`:

- `tools`

## Event Model

All review activity is tracked as events. Each event has a monotonically increasing `seq` number.

Event types:

- `explanation_requested` — reviewer asked for explanation on code lines
- `explanation_submitted` — agent submitted explanation for code lines
- `review_submitted` — reviewer submitted comments

Events are stored in the `events` table (one replay-safe log per project). Agent reads them via `get_pending_events` (non-blocking poll). Earliest-first per session; seq numbers are global and survive restarts.

## MCP Tools

### `request_code_review`

Joins the running letsreview server or starts the embedded one (see
[MCP Server](#mcp-server)), registers the repo through the server API with
the CLI heartbeat, creates a review session, opens the browser, and returns
session info with the event cursor.

Input:

```json
{
  "repoPath": "/absolute/path/to/repo",
  "mode": "working",
  "baseRef": "",
  "headRef": "",
  "harness": "agy",
  "model": "gemini-3.8-flash-low"
}
```

`mode` can be:

- `working`
- `staged`
- `refs`

For `refs`, provide `baseRef` and `headRef`.

`harness` and `model` are optional and decide which agent harnesses run the
review passes. Each value resolves in this order: the explicit tool
parameter, then the project config (`.letsreview/config.toml`,
`[harness.<pass>]` before `[harness]`), then the global config
(`~/.letsreview/config.toml`), then the built-in defaults. The layers pass
(the pipeline's first pass) decides whether a harness is configured at all.

#### Clarify (`needs_input`)

If neither the tool call nor any config file selects a harness,
`request_code_review` returns a **normal result** (never an error) and
starts nothing — no project, no session:

```json
{
  "status": "needs_input",
  "question": "Which harness should run this review?",
  "options": [
    { "name": "agy", "defaultModel": "gemini-3.8-flash-low", "structuredOutput": true, "readOnlySandbox": true },
    { "name": "codex", "defaultModel": "gemini-3.8-flash-low", "structuredOutput": true, "readOnlySandbox": true },
    { "name": "opencode", "defaultModel": "gemini-3.8-flash-low", "structuredOutput": true, "readOnlySandbox": false }
  ]
}
```

The calling agent relays the question to the user, then calls
`request_code_review` again with the chosen `harness` (and optionally
`model`). An unknown `harness` value fails closed with a tool error naming
the supported options (`agy`, `codex`, `opencode`) — the same fail-closed
rule the pipeline enforces at launch. `model` ids pass through to the
harness CLI unvalidated.

#### Start (`started`)

When a harness is resolved — explicitly, or from project/global config —
the review starts immediately (no clarify) and the result echoes exactly
what will run:

```json
{
  "status": "started",
  "sessionId": "...",
  "url": "http://127.0.0.1:55492/#/project/<id>/overview",
  "projectID": "...",
  "files": 3,
  "summary": "...",
  "lastEventSeq": 0,
  "harness": "agy",
  "model": "gemini-3.8-flash-low",
  "passes": [
    { "name": "layers", "harness": "agy", "model": "gemini-3.8-flash-low" },
    { "name": "describe", "harness": "agy", "model": "gemini-3.8-flash-low" },
    { "name": "security", "harness": "agy", "model": "gemini-3.8-flash-low" },
    { "name": "review", "harness": "agy", "model": "gemini-3.8-flash-low" }
  ]
}
```

`harness`/`model` mirror the layers pass; `passes` lists every pass in
pipeline order — per-pass `[harness.<pass>]` config overrides where set,
the shared values otherwise. The calling agent can state the decision
verbatim, e.g. "Running your review with agy (gemini-3.8-flash-low)".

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

The result also carries the session's staleness verdict:

```json
{
  "sessionId": "...",
  "summary": "…",
  "comments": [ … ],
  "stale": true,
  "staleReason": "diff_changed",
  "warning": "This review is stale (diff changed since review) — confirm with the user before editing code against it."
}
```

- `stale` is false with `staleReason: ""` and no `warning` for a fresh session
- `staleReason` is `diff_changed` (the live diff no longer matches the diff the
  review was made against) or `superseded` (a newer review exists for the project)
- when stale, relay `warning` to the user verbatim and confirm before editing
  code against this review

### `cancel_review`

Input:

```json
{
  "sessionId": "..."
}
```

Deletes the session on the server (`DELETE /api/projects/{projectID}/sessions/{id}`): its events, explanation requests, and explanations are removed. Reviewer comment history survives — rows detach from the session (linkage NULLed) and stay visible in the UI. Returns `cancelled` status; unknown sessions return an error.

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

### `get_feedback`

Fetch the reviewer comments that were sent to you and are still unresolved — the agent side of the "Send to agent" gate. Comments the reviewer never sent are invisible here, and comments they resolved since are dropped. Call after `get_pending_events` reports a `feedback_sent` event, or whenever the reviewer says they sent comments.

Input:

```json
{
  "sessionId": "..."
}
```

Response:

```json
{
  "sessionId": "...",
  "staleness": "diff_changed",
  "stale": true,
  "staleReason": "diff_changed",
  "warning": "This review is stale (diff changed since review) — confirm with the user before editing code against it.",
  "summary": "1 files changed with ...",
  "comments": [
    {
      "id": "abc123",
      "filePath": "main.go",
      "startLine": 1,
      "endLine": 2,
      "body": "Rename this for clarity.",
      "createdAt": "2026-05-15T...",
      "sentAt": "2026-05-15T...",
      "status": "stale"
    }
  ]
}
```

- `staleness` is the session-level verdict: `fresh`, `diff_changed` (the live
  diff no longer matches the diff the session was created against), or
  `superseded` (a newer session exists for the project)
- `stale`/`staleReason` restate the verdict as a machine-readable block —
  `false` with `""` for a fresh session — and `warning` is a fixed string to
  relay to the user verbatim when stale (absent when fresh)
- `status` collapses staleness per comment to `fresh` or `stale`; a stale
  anchor means re-check the code around it before editing
- `summary` is the session's AI summary, for context

After applying a comment's change, close it with `mark_feedback_applied`.

### `mark_feedback_applied`

Close a comment after you applied the requested change. Resolves the comment (same effect as `resolve_feedback`) and records your note so the reviewer sees `Applied by agent: <note>` in the UI. Only comments the reviewer actually sent to you (i.e. visible via `get_feedback`) can be closed — unknown or unsent comments are rejected with a clean error. The plain `resolve_feedback` tool stays unchanged and still works regardless of the gate.

Input:

```json
{
  "sessionId": "...",
  "commentId": "abc123",
  "note": "Renamed value() to count()"
}
```

`note` is optional (one line describing the applied change). The note is stored as a `feedback_applied` event; the response echoes `status: "applied"`.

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
   - `status: "needs_input"` instead? Relay the question and options to the user, then re-call with their chosen `harness` (and optionally `model`)
2. Periodically call `get_pending_events` with `sessionId` + `afterSeq`
3. On `explanation_requested` → call `submit_explanation`
4. On `review_submitted` → call `get_review_result` to get comments; on `feedback_sent` → call `get_feedback` to get the comments the reviewer sent you
5. Apply each comment as a code change, then close it: `mark_feedback_applied` with a short note (resolve + record), or plain `resolve_feedback` with the comment `id`
6. Update `afterSeq` from `lastSeq` after each poll

## HTTP API Summary

Change-stack endpoints (what the web UI uses):

```txt
GET /api/projects/{projectID}/change-stack/overview
GET /api/projects/{projectID}/change-stack/revision
GET /api/projects/{projectID}/change-stack/layers/{layerID}
GET /api/projects/{projectID}/change-stack/blast
GET /api/projects/{projectID}/change-stack/files          (every file WITH its full diff, bulk-loaded once by the files view)
GET /api/projects/{projectID}/change-stack/files/{path}  (one file with its full diff; fallback only)
GET /api/projects/{projectID}/change-stack/pipeline
GET /api/projects/{projectID}/change-stack/pipeline/log?pass=<name>  (captured agent stdout per pass)
GET /api/projects/{projectID}/change-stack/pipeline/inputs?pass=<name>  (per-invocation inputs: prompt, command line, staged payloads)
GET /api/projects/{projectID}/change-stack/pipeline/stream   (SSE: pipeline status until terminal)
POST /api/projects/{projectID}/change-stack/pipeline/retry
POST /api/projects/{projectID}/change-stack/pipeline/stop  (graceful: SIGTERM to harness process groups, 3s grace)
POST /api/projects/{projectID}/apply-suggestion    (write a suggested change into the working tree)
GET /api/projects/{projectID}/reviews              (submitted review history, newest first)
GET /demo.json                                     (bundled demo stack for static preview)
```

`overview` returns the whole stack view model: PR card, stats, summary,
findings, pre-merge checks, security review, and summarized layers (sections
dropped). `layers/{layerID}` returns one layer with full diff sections.
`blast` returns `{ stats, nodes, edges, securityConcerns }` for the
Security blast-radius page. `pipeline` returns the generation state machine
(`overall` plus per-pass status, harness, model, duration, error); `retry`
resumes from a failed pass (`202`) or reports a run in flight (`409`).
`revision` returns a cheap revision key used for 2s polling. Layer grouping
(`--layers-json`), findings/diagrams/blast radius (`--findings-json`), and
the review scope (`--base`, default working tree) are set from the CLI flags
of the owning server process.

`apply-suggestion` takes `{ filePath, startLine, endLine, code }` and
replaces lines `startLine..endLine` (1-based, inclusive) of `filePath` in
the reviewed repo with `code`. It backs the "Apply changes" button on
suggested-change code blocks in review findings and comments (bodies with
fenced code blocks). The next stack poll rebuilds from the changed diff, so
the applied edit appears in the UI immediately and the pipeline card marks
the previous run's artifacts stale.

Project registry and health:

```txt
GET    /api/health                                  ({"status":"ok"} — no project fields)
GET    /api/status                                  (read-only ops summary: server version + per-project branches, latest run, unresolved comment count — what `letsreview status` reads)
GET    /api/projects                                (list registered projects, oldest first)
POST   /api/projects                                (register/join with {"repoPath"})
DELETE /api/projects/{projectID}                    (close: delete the project and its review state)
POST   /api/projects/{projectID}/heartbeat          (called by CLI processes every 10s)
```

`GET /api/projects` returns
`[{ id, repoPath, repo, createdAt, lastPing, pinned }]`. The server expires
projects whose `lastPing` is older than 45s unless `pinned` (MCP-owned).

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
POST   /api/projects/{projectID}/sessions/{id}/feedback/send-to-agent
GET    /api/projects/{projectID}/sessions/{id}/feedback/pending
GET    /api/projects/{projectID}/sessions/{id}/feedback/applied
POST   /api/projects/{projectID}/sessions/{id}/feedback/{feedbackID}/applied
GET    /api/projects/{projectID}/sessions/{id}/agent-payload
POST   /api/projects/{projectID}/sessions/{id}/submit-review
POST   /api/projects/{projectID}/sessions/{id}/explanations
GET    /api/projects/{projectID}/sessions/{id}/explanations
GET    /api/projects/{projectID}/sessions/{id}/explanation-requests
GET    /api/projects/{projectID}/sessions/{id}/events?after={seq}   (review events after a sequence; [] when none, 404 off-project)
```

## Context Lines

Git diff context defaults to 3 lines.

`ContextLines` is accepted by server request structs and query parsing for live diff. Values:

- `<= 0` becomes `3`
- `> 200` becomes `200`

## State And Persistence

Review state lives in a local SQLite database (via `internal/store`) — the
source of truth for the server:

- projects (with `active` / `pinned` / `stale` lifecycle state)
- branches (one row per repo branch the server saw; refreshed when the
  reviewed diff changes)
- sessions (including the raw unified diff each was created against)
- comments (human feedback and submitted agent snapshots, with resolved
  status)
- review events (explanation_requested, explanation_submitted,
  review_submitted) — the replay source after a restart
- explanations, explanation requests
- pipeline runs (state, pid, per-pass records, harness error output)
- summaries and diagrams imported or recorded per pipeline run

Browser state (viewed files, UI selections, composer drafts) is in memory per
tab; refreshing the page resets it. The hash route (project + layer + file)
is the shareable part of the URL.

### Database location

The server resolves the database file in this order:

1. `--db` flag: `letsreview ~/repo --db /path/to/review.db`
2. config `[db].path` (`~` expands; `:memory:` gives an ephemeral database)
3. `LETSREVIEW_DB` environment variable
4. default: `~/.letsreview/letsreview.db`

The directory is created with `0700` and the file kept `0600`. The schema is
created by versioned migrations (`internal/store/migrations`); re-opening an
already-migrated database applies nothing.

### Restart behavior

Stopping the server and starting it again on the same database restores
projects, sessions, comments (with resolved state), explanations, the review
event log, and the review history served by `GET .../reviews`. Projects whose
CLI process stopped heartbeating are marked `stale` in the database and stay
out of the live project list; a late heartbeat revives them. Pipeline
results are served from the newest recorded run row, so the UI keeps
reporting the last run's state after a restart (flagged stale when the
diff moved on).

### Graceful shutdown

SIGINT/SIGTERM (including `letsreview stop`) run a graceful sequence on the
server process: live AI pipelines are canceled first — each harness runs in
its own process group and dies with the pass — then in-flight HTTP requests
drain with a 5s deadline, pipeline goroutines record their terminal run
rows, the store closes (WAL checkpoint happens on close), and finally the
server drops its own pid-file entry. A second signal exits immediately. A
run interrupted this way is recorded as `errored` with the harness cancel
reason, so the UI shows the failure instead of spinning.

### Orphaned runs after a crash

A server killed outright (`SIGKILL`, power loss) cannot finish its run rows:
they stay `running` in the database. The next server boot repairs that
before serving — every `running` row becomes `errored` with
`error_message = 'interrupted by server restart'`. Seeing that message is
the expected mark of a crashed run, not a bug: the UI reports the run as
failed and offers the usual retry.

### Branch sweep (gone branches)

Branches are first-class rows: every branch the server saw gets one, and
pipeline runs, sessions, diagrams and events hang off it. When a branch is
merged and then deleted in its repo — the normal end of a review branch —
its row is stale data, and the sweep cleans it up:

- **On every server boot** (right after the orphan-run repair) each
  branches row is checked against its repo with
  `git rev-parse --verify --quiet refs/heads/<name>`. A gone ref deletes
  the row; the foreign-key cascades remove that branch's runs, summaries,
  diagrams, sessions, explanations, explanation requests and events.
- A **repo directory that no longer exists** counts as finished work: all
  of its branch rows are swept.
- Present branches are kept — merged or not. The boot sweep never touches
  merged-but-present branches; the CLI's `--merged` flag sweeps those on
  demand (base is `main`, else `master`).

The **project row always stays** — the sweep sweeps branches, never
projects. **Comment history always survives**: comments detach (their
session and branch references go NULL) and keep their `branch_name`
snapshot, so old feedback stays readable after the branch and its sessions
are gone. Each sweep logs one line per branch:

```txt
swept <project path> <branch>: N runs, M sessions, K comments kept
```

The manual sweep (dry run by default) is [`letsreview sweep`](#letsreview-sweep).

### Run retention (prune)

Pipeline runs are kept under a simple retention rule — a run survives when

- it is among the **newest 20 of its project**, or
- it was created within the last **30 days**.

Everything else is deleted. The delete cascades to the run's summaries and
diagrams; **comment history always survives** (comments detach — their run
reference goes NULL — and keep their text), and the project row always
stays. **Review events are never pruned by run retention**: events are
session-scoped (they hang off sessions, which cascade from branches, not
runs), so old events only go when their session or branch does.

The policy runs in three places:

- **On every server boot**, right after the gone-branch sweep.
- **After every run reaches a terminal state** (successful, errored, or the
  ready skip), for that run's project — so a busy project never grows past
  the window between runs.
- On demand via [`letsreview prune`](#letsreview-prune), dry run by
  default, with `--keep` / `--days` overrides and an optional `--vacuum`.

Each application logs one line per affected project:

```txt
pruned <project path>: N of M run(s) deleted, K kept
```

With `LETSREVIEW_PIPELINE_DEBUG=1` the boot prune additionally reports the
surviving run count and the database file size.

### Harness output bound (raw_output)

The `raw_output` capture of a pipeline run is bounded where it becomes
durable: while a run is in flight the store keeps a trailing 1 MiB window
(`MaxRawOutputBytes`, failures surface at the end of stdout). When the run
reaches a terminal state the adapter rewrites the column once into the
final bounded form — the **first 8 KiB**, an elision note
(`[letsreview] output elided: N bytes omitted`), and the **last 64 KiB**.
layergen's in-memory capture (32 MiB) is untouched and stays available for
parsing; only the bounded form is stored, so a captured row never exceeds
~72 KiB.

### Legacy import (one-time, best-effort)

On the first open of an empty database, the server imports pre-SQLite
history if present: `<repo>/.git/letsreview/reviews.json` (submitted reviews
→ sessions + agent comments) and the pipeline's `findings-output.json`
(summaries + diagrams, anchored to a synthetic finished run). The import is
guarded per project (`meta` table) and never fails the server start; errors
are logged only.

## Operations

The operator runbook for the review database and the server process: where
the data lives, how to back it up and restore it, what the single-owner
lock means, how schema upgrades happen, and what to do after a crash. The
data-model semantics live in [State And Persistence](#state-and-persistence);
this section is the procedure view.

### Backup and restore

Everything the server persists is a single SQLite file, resolved in this
order (details in [Database location](#database-location)):

1. `--db` flag
2. config `[db].path`
3. `LETSREVIEW_DB` environment variable
4. default: `~/.letsreview/letsreview.db`

**Automatic pre-migration snapshots.** When a binary with new migrations
opens a database that still has migrations pending, it first snapshots the
file with `VACUUM INTO` as `<db>.backup-<schema-version>-<unix-ts>` (for
example `~/.letsreview/letsreview.db.backup-1-1758880800`), then rotates
old snapshots so the newest **3** survive. Snapshots are plain SQLite
database files, kept `0600` next to the database, and a failed snapshot
aborts the open — the database is never migrated without one. No other
backups are taken automatically: the snapshots protect against a bad
migration, not against disk loss.

**Manual backup.** Stop the server first (`letsreview stop` or SIGINT) —
the single-owner lock below keeps other letsreview processes out anyway,
and the graceful close checkpoints the WAL so the `.db` file alone is
complete. Then copy the file, or use the sqlite3 CLI:

```sh
sqlite3 ~/.letsreview/letsreview.db ".backup '/backups/letsreview-$(date +%F).db'"
```

A plain file copy **while the server runs** is not a reliable backup:
recent commits can sit in the `-wal` sidecar and never reach the copy.

**Restore.** Stop the server, remove the old file's stale `-wal`/`-shm`
sidecars (they belong to the old write-ahead log and must not be paired
with the restored file), put the backup in place, start again. The
`.lock` sidecar needs no attention — its lock died with the stopped
server. A pre-migration snapshot restores by exactly this procedure.
Optional sanity check before starting:

```sh
sqlite3 /path/to/restored.db "PRAGMA integrity_check;"
```

### Single-owner lock

A file-backed database belongs to exactly one letsreview process at a
time. Opening it takes an exclusive non-blocking `flock` on the sidecar
`<db>.lock`, held until the store closes, and the owner stamps its pid
into the sidecar. A second opener fails fast — it never waits — with the
`database in use` error (`store.ErrDatabaseLocked`), naming the holder's
pid and the join hint:

```txt
database in use by another letsreview process (pid 12345) — stop the
server or join it with `letsreview -a <addr>` (~/.letsreview/letsreview.db)
```

Enforced everywhere a letsreview process opens the file:

- a second **server** refuses to open a database a running server owns;
- `letsreview sweep` and `letsreview prune` **refuse** while a server owns
  the database — stop the server first, or work through the running one;
- `letsreview doctor` turns the same failure into its database check
  result, reporting the holder's pid and the stop-or-join hint (it opens
  and immediately closes the store);
- `letsreview mcp` never opens the file at all while a healthy server
  answers on the address: it joins as an HTTP client instead.

The escape hatch is joining, not concurrent opening:
`letsreview -a <addr> <repo>` registers the repo with the running server.

After a crash there is no stale lock to clean up: the kernel drops the
`flock` when the owning process dies and the next `Open` takes it. The pid
left behind in the sidecar may name a dead process — that is harmless.

### Upgrade path

Migrations are embedded in the binary and applied automatically by the
same `Open` that starts the server (or runs `sweep`/`prune`/`doctor`).
Before anything is written the binary snapshots the database (see
[Backup](#backup-and-restore)), then applies each pending script in its
own transaction together with its `migrations` row — a failing script
rolls back both its schema changes and its version row, leaving the
database on the old schema with the snapshot as the rollback point.
Re-opening an already-migrated database applies nothing.

Downgrades are refused, not guessed: a database written by a **newer**
letsreview fails to open with `database written by a newer letsreview`
(`store.ErrNewerSchema`), naming the binary's and the database's schema
versions, before anything is written. The fix is to upgrade the binary —
an older binary must never guess at a schema it cannot know. `letsreview
doctor` surfaces this as a failed database check with the same hint.

Read the applied migration versions with:

```sh
sqlite3 ~/.letsreview/letsreview.db \
  "SELECT version, name, datetime(applied_at, 'unixepoch') FROM migrations ORDER BY version;"
```

A successful `doctor` database check reports the same version as
`schema v<N> (accepted by this binary)`.

### Data management at a glance

The full semantics are in [Branch sweep](#branch-sweep-gone-branches),
[Run retention](#run-retention-prune) and
[Harness output bound](#harness-output-bound-raw_output). The operator
summary:

| Concern | Policy | Applied |
| --- | --- | --- |
| Pipeline runs | keep the newest **20** per project and everything newer than **30 days** | every server boot, every run reaching a terminal state (per project), and `letsreview prune` |
| Gone branches | branch rows and their cascaded runs/sessions deleted; merged-but-present branches only with `--merged` | every server boot, and `letsreview sweep` |
| Comment history | always survives both — rows detach (session/branch/run reference NULLed) and keep their `branch_name` snapshot and text | — |
| Review events | session-scoped, never run-pruned; they go only when their session or branch does | — |
| Run `raw_output` | stored bounded: first **8 KiB** + elision note + last **64 KiB** (~72 KiB max per row) | terminal write of each run |
| `:memory:` database | config `[db] path = ":memory:"` is ephemeral: nothing survives the process | — |

Both deletion CLIs are dry-run by default (`--live` writes), and
`letsreview prune --vacuum` only acts together with `--live`.

### Diagnostics

- **`letsreview doctor`** — one PASS/FAIL line per check with a fix hint:
  config, database, harnesses, server, environment
  ([details](#letsreview-doctor)). Exits `0` only when every check passes,
  `1` otherwise. The database check doubles as the upgrade check above.
- **`letsreview status`** — read-only summary of the running server: the
  server version, then per project the registered path, state
  (`active`/`stale`/`pinned`), branch rows with last-seen times, the
  latest pipeline run (state, created/finished times, error message) and
  the unresolved comment count; `--json` for the raw payload
  ([details](#letsreview-status)).
- **Logging** — one `log/slog` JSON handler on stderr for the whole
  process, tiered by `--log-level debug|info|warn|error` with
  `LETSREVIEW_LOG` as the fallback (an explicit flag wins)
  ([Logging](#logging)).
- **Expected, not a bug:** pipeline runs failed with
  `errored: interrupted by server restart` are the mark of a previously
  crashed run, repaired on boot — see
  [Orphaned runs after a crash](#orphaned-runs-after-a-crash).

### Security model

- **Local-only by default.** The server binds `127.0.0.1:55492`
  (`--addr`/`-a`, falling back to config `[server] addr`). The root server
  refuses a non-loopback `--addr` at startup unless `--allow-remote` is
  passed — the local server has no authentication, so a non-loopback bind
  exposes repo diffs and review fixes to anyone who can reach the address.
  With `--allow-remote` the server starts but prints a warning. Wildcard
  binds (`:55492`, `0.0.0.0`) and hostnames that resolve to any
  non-loopback address count as non-loopback.
- **Host/Origin pinning.** Every served request (root CLI server and the
  MCP-embedded server alike) passes a guard derived from the address the
  listener actually bound:
  - **Host** (every request) must name the bound `host:port` or the
    `localhost` alias — the DNS-rebinding defense; a page that points an
    attacker hostname at 127.0.0.1 carries the wrong `Host` and is rejected
    with `403` before routing. A missing `Host` header is rejected too.
  - **Origin/Referer** (POST/PATCH/PUT/DELETE only) must, when present,
    name this server over `http` — the cross-origin defense. Headerless
    clients (`curl`, the CLI, the MCP client) send neither header and stay
    allowed; a `null` origin, non-http scheme or other-host value fails
    closed.
  The port is exact: `http://localhost:<port>` and the bound spelling work,
  other aliases do not. Because the allowed set comes from the *bound*
  listener address, `--allow-remote` lifts the bind refusal but not the
  pinning — a client reaching the server under some other hostname or IP
  still gets `403`. Reaching a remote machine's server through a tunnel
  that preserves `localhost` (e.g. `ssh -L`) keeps working.
- **No secrets.** The database stores review data only: projects,
  branches, sessions, comments, events, explanations, pipeline runs,
  summaries and diagrams. Config files carry harness names and model ids,
  never API keys; harness authentication lives in the harness CLIs' own
  configuration (`agy`, `codex`, `opencode`), which the pipeline merely
  invokes.
- **No execution exceptions for review agents.** The prompt-level policy
  bans commands outright: reporting runs through the `letsreview-append`
  MCP server the run stages into the harness, whose `add`/`del` tools
  write only the run's `output/result.jsonl`. Semantic validation of rows
  happens at fold time (forged evidence ids and invented paths surface as
  diagnostics and never enter published artifacts); `inputs/` stays
  read-only. `codex` keeps `-s read-only`
  and reports on stdout instead — no workspace-write exception exists.

### Crash playbook

| Event | What happens | What to do |
| --- | --- | --- |
| Server killed outright (`SIGKILL`, power loss) | run rows stay `running`; the OS releases the database lock at process death | nothing — the next boot repairs the rows to `errored: interrupted by server restart` before serving, re-runs the sweep/prune boot hooks, and takes the lock; retry the run from the UI |
| A pass fails with "no rows for this pass … the agent appended nothing" | the harness returned but appended no WAL rows (model behavior, soft-denied tools, or an MCP connection failure — the harness transcript has the detail) | rerun with `LETSREVIEW_PASS_LOGS=1` (streams every pass's harness stdout to stderr) and `LETSREVIEW_KEEP_RUN=1` (keeps the run's `inputs/`, `output/`, `.agents/` for inspection); the UI run view carries the same pass logs |
| Graceful stop (SIGINT/SIGTERM, `letsreview stop`) | pipelines canceled first (each harness process group dies), in-flight HTTP drains with a 5s deadline, pipeline goroutines record their terminal run rows, the store closes with a WAL checkpoint, the pid entry is removed last | see [Graceful shutdown](#graceful-shutdown) |
| Second signal during shutdown | immediate exit (exit code `128 + <signal>`); whatever the graceful sequence had not finished is finished by the next boot's repair hooks | nothing |
| `letsreview stop` | SIGTERMs every live pid entry, waits for each graceful sequence, resorts to SIGKILL only when one hangs | see [PID File](#pid-file) |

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

Each `letsreview` server process appends its PID on start. On exit — including the graceful SIGINT/SIGTERM sequence — it removes its own entry; other entries are left alone. If the file becomes empty, it is deleted.

`letsreview stop` reads all entries, skips stale ones, and SIGTERMs the live servers. It then waits for each server's graceful sequence to finish (pipeline kill, HTTP drain, store checkpoint — up to 15s) before reporting `stopped`, resorting to SIGKILL only then, and clears the file only when no live entry remains.

## Troubleshooting

### `listen on 127.0.0.1:55492` fails

Another server may already be running. Current CLI tries to join it by registering repo. If join also fails, use different address:

```sh
./letsreview --addr 127.0.0.1:6000 /path/to/repo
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

Check you restarted against the same database — `--db`, config `[db].path`,
and `LETSREVIEW_DB` must all point at the same file. A `:memory:` database
intentionally keeps nothing beyond the running process.

### MCP cannot connect

Make sure address matches:

```sh
./letsreview mcp --addr 127.0.0.1:55492
```

If MCP starts its embedded HTTP server itself, it uses the same address
value. If a foreign process holds the address, `letsreview mcp` refuses to
start its tools with an `address ... is in use by a non-letsreview server`
error — stop that process or pick another address.

### `database in use` error

The review database is single-owner: a running server holds the
`<db>.lock` `flock`, and `sweep`/`prune`/`doctor`/a second server fail
fast with `database in use by another letsreview process (pid …)` while it
runs. Stop the server (`letsreview stop`) or join it
(`letsreview -a <addr> <repo>`); see [Single-owner lock](#single-owner-lock).

### Nothing generated — empty diff

An empty review scope never starts the AI passes: the CLI prints
`no differences to review — skipping the AI pipeline` and records a
`ready` run row (a finished run with no pass output, not an error). Make
working-tree changes, or review a `--base` range
(e.g. `--base main...HEAD`) that differs.

### `Stale` badge on a review

The header and comments page show an orange `Stale` badge when the
session's output no longer matches the project's live state — hover for
the reason:

- `diff_changed` — the live diff changed since the review; line anchors
  may be off.
- `superseded` — a newer review exists for this project; work from that
  one.

Stale is honest labeling, not deletion: comments stay readable and
resolved stays resolved. The same verdict rides the MCP
`get_review_result`/`get_feedback` payloads (`stale`/`staleReason`).

### Pipeline stream shows disconnected

`GET .../change-stack/pipeline/stream` only exists while a run is active;
the server closes it right after the terminal event, and the UI falls back
to its normal 2-second polling on any stream error. A closed/disconnected
stream between runs is the designed state, not a failure — see
[Pipeline status stream (SSE)](#pipeline-status-stream-sse).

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
