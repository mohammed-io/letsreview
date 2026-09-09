# letsreview × CodeRabbit Revamp — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rebuild letsreview as a CodeRabbit-style AI diff review view — embedded one-shot agent (opencode/pi/codex) produces grouped walkthrough + explanations + severity findings + risk; canvas UI with vertical project tabs; MCP read tools.

**Architecture:** Phased strangler, UI-first with frozen mock fixtures as the schema contract. DOM chrome + single-canvas diff (virtualized flat row list). New packages `internal/agent` (one-shot runner) and `internal/analysis` (debounced focus-gated engine). MCP feedback path unchanged; read-only tools added.

**Tech Stack:** Go stdlib + `BurntSushi/toml` (only new dep) + cobra (existing); vanilla JS + `<canvas>` 2D (existing pattern); agent CLIs `opencode run` / `pi -p` / `codex exec`.

**Spec:** `docs/superpowers/specs/2025-09-09-coderabbit-revamp-design.md` — executors read spec + this plan.

## Global Constraints

- Default bind `127.0.0.1:55492`. Localhost only. No code leaves the machine.
- Go stdlib first; the ONLY new dependency allowed is `github.com/BurntSushi/toml`.
- Canvas renders all diff rows; no DOM per diff line. DOM only for chrome (tabs, header, chips, modals).
- **ALL existing keybindings survive byte-identical behavior** (`j/k`, `shift+arrow` selection, `⌘+Enter` save, `c`/`v`/`x` file nav, everything in the shortcuts modal). New bindings are additive only: `enter` expand finding, `d` dismiss, `p`/`P` cycle project, `1-9` category filter, `r` re-analyze.
- `gofmt` on all Go changes. `git init` never runs in app code.
- Gate commands (must pass before any commit):
  ```sh
  GOCACHE=/private/tmp/letsreview-gocache go test ./...
  GOCACHE=/private/tmp/letsreview-gocache go vet ./...
  GOCACHE=/private/tmp/letsreview-gocache go build .
  ```
- Doc sync: MCP tool changes update `internal/mcp/server.go` descriptions + `HANDBOOK.md` + `README.md` together; CLI flag changes update `HANDBOOK.md` CLI Flags + `README.md` CLI section; HTTP changes update `HANDBOOK.md` HTTP API Summary.
- No secrets stored; no network calls except localhost + local agent CLIs.

## Execution Model (herdr fleet)

- One implementer agent pane per task, sequential within a phase; phases sequential (1 → 6).
- **UI lane** (Tasks 1.1–1.5, 6.1–6.2): agent runs with model `zai/glm-5.3-flash` (e.g. `herdr agent start ui-1-1 --kind opencode --pane <p> -- --model zai/glm-5.3-flash`).
- **Go lane** (all others): default model of the harness agent.
- **Reviewer agent** gates every task: reads the diff since the task's base commit, runs the three gate commands, checks acceptance criteria + keybinding regression (UI tasks), replies APPROVED or BLOCKED with findings. Task is done only on APPROVED.
- Playwright (webapp-testing skill) captures screenshots at the end of UI tasks; screenshots land in `agent-work/shots/` for owner review.

---

## File Structure Map

```
internal/server/web/fixtures/walkthrough.json   # frozen schema contract (Task 1.1)
internal/server/web/fixtures/mock-session.js    # mock diff data for ?mock=1 (Task 1.1)
internal/server/web/index.html                  # restructured shell (Task 1.2)
internal/server/web/styles.css                  # new tokens + shell styles (Task 1.2)
internal/server/web/app.js                      # rewritten: state, tabs, row model, canvas (Tasks 1.2–1.4, 2.3)
internal/server/walkthrough.go                  # Go types + store cache + dismiss (Task 2.1)
internal/server/walkthrough_test.go
internal/server/server.go                       # new routes, focused heartbeat, engine hook (Tasks 2.2, 2.3, 4.2)
internal/agent/agent.go                         # Backend iface + Walkthrough types (Task 3.1)
internal/agent/backends.go                      # opencode/pi/codex (Task 3.1)
internal/agent/prompt.go                        # prompt builder (Task 3.2)
internal/agent/parse.go                         # output parser/validator (Task 3.2)
internal/agent/agent_test.go, parse_test.go, backends_test.go
internal/agent/config.go                        # .letsreview resolution (Task 3.3)
internal/agent/config_test.go
internal/analysis/engine.go                     # state machine (Task 4.1)
internal/analysis/engine_test.go
internal/analysis/chunk.go                      # big-diff chunking (Task 4.3)
internal/mcp/server.go                          # read tools (Task 5.1)
internal/mcp/server_test.go
main.go                                         # --agent/--model/--timeout/--debounce flags (Task 3.3)
HANDBOOK.md, README.md                          # doc sync (Task 5.2)
agent-work/shots/                               # Playwright screenshots
```

---

# PHASE 1 — UI revamp with mock walkthrough (GLM 5.3-flash lane)

### Task 1.1: Freeze the contract — walkthrough fixture + mock session data

**Files:**
- Create: `internal/server/web/fixtures/walkthrough.json`
- Create: `internal/server/web/fixtures/mock-session.js`
- Create: `internal/server/web/fixtures/mock-projects.js`

**Interfaces:**
- Produces: `walkthrough.json` — exact shape later Go types must unmarshal (asserted by test in Task 3.1). `mock-session.js`/`mock-projects.js` expose globals `window.MOCK_SESSION`, `window.MOCK_PROJECTS` consumed by app.js mock mode (Task 1.2).

- [ ] **Step 1: Write `walkthrough.json`** — this exact content:

```json
{
  "diffHash": "mock-hash-0001",
  "backend": "opencode",
  "model": "zai/glm-5.3-flash",
  "risk": { "level": "medium", "rationale": "New auth token path lacks a revocation check; remaining changes are additive UI and tests." },
  "categories": [
    { "key": "user-facing", "label": "User-facing", "icon": "✨", "description": "Visible behavior in the review UI", "files": ["internal/server/web/app.js", "internal/server/server.go"] },
    { "key": "tests", "label": "Tests", "icon": "🧪", "description": "Coverage for the new flow", "files": ["internal/server/server_test.go"] },
    { "key": "config", "label": "Configuration", "icon": "⚙️", "description": "Environment and defaults", "files": [".letsreview/config.toml"] }
  ],
  "files": [
    { "path": "internal/server/web/app.js", "categoryKey": "user-facing", "summary": "Adds focus heartbeat to the live poll", "explanation": "The poll now appends ?focused=1 only while the window is focused, visible, and this project's tab is selected. This is what gates server-side re-analysis." },
    { "path": "internal/server/server.go", "categoryKey": "user-facing", "summary": "New walkthrough + findings endpoints", "explanation": "Four routes added around the existing project scope: walkthrough read, findings dismiss, analyze force, and the projects listing that powers the tab strip." },
    { "path": "internal/server/server_test.go", "categoryKey": "tests", "summary": "Handler tests for new endpoints", "explanation": "Table tests cover the walkthrough read (current + by hash), dismissal fingerprinting, and the analyze 409-when-running path." },
    { "path": ".letsreview/config.toml", "categoryKey": "config", "summary": "Project-level agent defaults", "explanation": "Overrides the personal default model for this repo only; style.md still layers on top." }
  ],
  "findings": [
    { "id": "fnd-1", "filePath": "internal/server/server.go", "startLine": 412, "endLine": 419, "severity": "critical", "kind": "bug", "title": "Token not checked against revocation list", "body": "Problem: the bearer token is validated for signature only. Why: revoked tokens stay valid until expiry, so a leaked token cannot be killed. Suggested fix: check the revocation set inside ValidateToken before the signature check returns.", "suggestion": "if revoked.Has(tok.ID) { return ErrRevoked }" },
    { "id": "fnd-2", "filePath": "internal/server/web/app.js", "startLine": 136, "endLine": 137, "severity": "warning", "kind": "perf", "title": "Full diff refetch on every focus change", "body": "Problem: focus flips trigger an immediate refetch. Why: rapid tab switching hammers /live. Suggested fix: debounce the focus-driven refetch by one poll tick.", "suggestion": "" },
    { "id": "fnd-3", "filePath": "internal/server/server_test.go", "startLine": 88, "endLine": 90, "severity": "nit", "kind": "style", "title": "Test name doesn't state the behavior", "body": "Problem: TestHandler2 verifies dismissal fingerprint stability. Why: the name hides the invariant a reader cares about. Suggested fix: rename to TestDismissFingerprintStableAcrossRuns.", "suggestion": "" }
  ],
  "generatedAt": "2025-09-09T12:00:00Z",
  "durationMs": 8400,
  "truncated": false
}
```

- [ ] **Step 2: Write `mock-session.js`** — a JS file setting `window.MOCK_SESSION` shaped exactly like the API's session JSON: `{ id: "mock-session", title: "Working tree", createdAt: "...", request: { mode: "working" }, files: [...], summary: "4 files", stats: { files: 4, additions: 84, deletions: 12 } }`. The `files` array uses the gitdiff JSON shape verbatim (`path`, `status`, `additions`, `deletions`, `hunks: [{ header: "@@ -10,7 +10,9 @@", lines: [{ kind: "context"|"add"|"del", oldNumber, newNumber, text }] }]`). Include 4 files matching `walkthrough.json` paths; the two Go/JS files get hunks whose line numbers overlap the fixture's findings so findings pin visibly (e.g. `server.go` hunk covering lines 405–425, finding fnd-1 at 412–419). Use realistic code text, ≥ 12 lines per hunk.
- [ ] **Step 3: Write `mock-projects.js`** — `window.MOCK_PROJECTS = [{ id: "proj-alpha", repo: "code-review-assistant", repoPath: "/tmp/alpha", dirty: true, walkthrough: { status: "idle", hash: "mock-hash-0001", risk: "medium" } }, { id: "proj-beta", repo: "other-repo", repoPath: "/tmp/beta", dirty: false, walkthrough: { status: "scheduled", hash: "", risk: "" } }]` (two projects so the tab strip is demonstrably multi-project).
- [ ] **Step 4: Verify** — `python3 -m json.tool internal/server/web/fixtures/walkthrough.json > /dev/null && echo OK`; gate commands green.
- [ ] **Step 5: Commit** — `git add internal/server/web/fixtures && git commit -m "feat(web): freeze walkthrough schema contract fixtures"`

### Task 1.2: UI shell — vertical tabs, walkthrough header, category chips, grouped file list (mock mode)

**Files:**
- Modify: `internal/server/web/index.html` (full restructure)
- Modify: `internal/server/web/styles.css` (tokens + shell; keep existing token names working)
- Modify: `internal/server/web/app.js` (state + boot; diff rendering still old until Task 1.3)

**Interfaces:**
- Consumes: `window.MOCK_PROJECTS`, `window.MOCK_SESSION`, `fixtures/walkthrough.json` (fetch).
- Produces: `state.projects`, `state.activeProject`, `state.walkthrough` (fixture shape), `api()` keeps working; DOM ids: `#project-tabs`, `#tab-add`, `#walkthrough-header`, `#risk-badge`, `#model-chip`, `#analyze-btn`, `#analysis-pill`, `#category-chips`, `#file-list`, `#diff-canvas` (kept).

- [ ] **Step 1: Restructure `index.html`** — layout skeleton:

```html
<body>
  <main class="app">
    <nav id="project-rail">
      <div id="project-tabs"></div>
      <button id="tab-add" title="Add project">+</button>
    </nav>
    <section class="content">
      <header id="walkthrough-header">
        <span id="risk-badge"></span>
        <span id="risk-rationale"></span>
        <span id="model-chip"></span>
        <span id="generated-at"></span>
        <button id="analyze-btn">⟳ Analyze</button>
        <span id="analysis-pill"></span>
      </header>
      <div id="category-chips"></div>
      <div class="split">
        <aside id="file-panel">
          <ul id="file-list"></ul>
          <div id="metrics">…keep existing metric nodes…</div>
        </aside>
        <section class="diff-area">
          <canvas id="diff-canvas"></canvas>
          …keep existing modals: #inline-review, #comments-modal, #agent-payload-modal, #shortcuts-modal…
        </section>
      </div>
    </section>
  </main>
  <script src="fixtures/mock-projects.js"></script>
  <script src="fixtures/mock-session.js"></script>
  <script src="app.js"></script>
</body>
```

Move existing feedback/explanation/shortcut markup into the new containers unchanged (same ids, same handlers). Keep `idiomorph.min.js` include.

- [ ] **Step 2: styles.css** — add tokens as CSS custom properties that mirror the canvas palette (single source): `--sev-critical:#f85149; --sev-warning:#d29922; --sev-nit:#58a6ff; --sev-info:#8b949e; --risk-high/medium/low` (same red/amber/green), `--rail-bg`, `--chip-*`. Rail: fixed left column ~56px icon rail expanding to 200px on hover is NOT needed — plain 200px vertical tabs, flex column. Use flex for all 1D layouts (repo rule). Dark theme continues from existing palette.
- [ ] **Step 3: app.js boot + mock mode** — new state shape:

```js
const state = {
  projects: [], activeProject: null,
  walkthrough: null, activeCategory: "all",
  // existing fields kept: sessions, activeSession, activeFile, flatLines, selected,
  // liveData, pollInterval, creatingSession, inlineReviewOpen, pendingReviewOpen,
  // viewedFiles, focusedCommentIndex, explanations, explanationPollInterval,
  // motionCount, focusZone, projectID (now derived from activeProject)
};
const MOCK = new URLSearchParams(location.search).has("mock");
```

Boot: if `MOCK` → `state.projects = window.MOCK_PROJECTS; state.activeProject = state.projects[0]; state.walkthrough = await fetch("fixtures/walkthrough.json").then(r => r.json()); state.liveData = window.MOCK_SESSION;` render shell, render file list grouped by category, keep old canvas path working on `window.MOCK_SESSION.files`. Non-mock mode: existing behavior through new shell (project from `?project=`).
- [ ] **Step 4: Render functions** — `renderTabs()` (active class, dirty badge `+84−12`), `renderWalkthroughHeader()` (risk badge 🔴/🟡/🟢 + rationale, `backend · model`, "generated Xs ago", pill states: `analyzing…`|`scheduled`|`failed — retry`|`truncated ⚠`|empty), `renderCategoryChips()` (icon label count; click filters file list; `active` state), `renderFileList()` (grouped: category header row `▾ ✨ User-facing` collapsible, file rows with `+a −d`), `selectProject(id)` (switch tab; mock mode just re-renders).
- [ ] **Step 5: Verify** — gate green; `?mock=1` in a browser: tabs render, header shows 🟡 Medium + `opencode · zai/glm-5.3-flash`, chips with counts, grouped list, old canvas still draws mock files. Screenshot `agent-work/shots/task-1-2.png` via Playwright. Existing keybindings still work on the canvas.
- [ ] **Step 6: Commit** — `git commit -m "feat(web): project rail, walkthrough header, category chips in mock mode"`

### Task 1.3: Canvas row model — one virtualized flat row list

**Files:**
- Modify: `internal/server/web/app.js` (diff column rewrite)

**Interfaces:**
- Consumes: `state.liveData.files` + `state.walkthrough` (+ dismissed set `state.dismissed: Set<findingId>`).
- Produces: `buildRows(files, walkthrough, dismissed, expanded)` → `[{type, height, data}]`; types: `file-header | explanation-card | hunk-header | diff-line | finding-collapsed | finding-expanded | comment-pin`. `renderCanvas()` draws visible window; `rowAt(y)`; `layout()` measures heights.

- [ ] **Step 1: Implement `buildRows`** — pure function, one row array per whole diff scroll: for each file → `file-header` (path, +a−d, status), then if walkthrough has this file → `explanation-card` (file.summary bold + explanation prose, wrapped, measured), then per hunk → `hunk-header`, then per line → `diff-line` (old/new numbers + text + kind color as today); after the line matching a finding's start line → insert finding rows: `finding-collapsed` (severity dot, title, kind chip, one row) or `finding-expanded` (title / body paragraphs / suggestion code block / actions row: `Copy` `Dismiss`); after a line range with a human comment (existing feedback) → `comment-pin` (💬 + first line of body).
- [ ] **Step 2: Renderer** — extend the existing canvas draw loop: `ctx.fillText` per row type; explanation cards = rounded rect panel (`--panel-bg` token) with wrapped text (existing wrap helper or new `wrapText`); findings: colored left bar by severity + chip; expanded body uses the diff text color; suggestion block monospace on inset panel. Row heights: diff-line = lineHeight (existing), cards = measured. Scroll = existing canvas scroll logic re-based on total row height. `devicePixelRatio` handling kept.
- [ ] **Step 3: Focus/selection semantics preserved** — `j/k` move a row cursor; when cursor lands on a diff-line, behave exactly as today's line selection (`shift+arrow` extend, `c`-flow comment creation unchanged — selection still keyed on diff-line rows only). Findings are cursor-stops but never join a selection.
- [ ] **Step 4: Verify** — `?mock=1`: all three findings visible pinned to their lines, expand on `enter`/click, collapse; explanation cards above hunks; comment pins from any mock feedback still render; screenshot `agent-work/shots/task-1-3.png`. Regression: j/k, shift+j/k, ⌘+Enter comment save, file open keys — all still work (manual checklist + Playwright).
- [ ] **Step 5: Commit** — `git commit -m "feat(web): unified canvas row model with findings and explanation cards"`

### Task 1.4: Finding interactions + additive keybindings + shortcuts modal

**Files:**
- Modify: `internal/server/web/app.js`

**Interfaces:**
- Produces: `state.dismissed: Set`, `state.expandedFindings: Set`, `dismissFinding(id)`, `toggleFinding(id)`, `copySuggestion(text)`; keybindings: `enter` (expand/collapse finding at cursor), `d` (dismiss/restore finding at cursor), `p`/`P` (next/prev project tab), `1`–`9` (category filter), `r` (re-analyze; mock mode → pill flashes `analyzing…` then back).

- [ ] **Step 1: Interactions** — click/`enter` toggles expanded (row splice + redraw); `d` or Dismiss button adds to `state.dismissed`, row collapses to a 1-line struck-through "dismissed" stub with `d` to restore; Copy button uses `navigator.clipboard.writeText`; rationale tooltip on risk badge hover (title attr is fine for v1).
- [ ] **Step 2: Keybindings** — extend the existing keydown handler; **do not touch any existing case**; add the new cases above; `p/P` wraps around `state.projects`; digits map to `state.walkthrough.categories[n-1].key`, `0` = all.
- [ ] **Step 3: Shortcuts modal** — append rows for the new bindings to the existing modal table (no removals).
- [ ] **Step 4: Verify** — Playwright: dismiss → stub appears → restore; `p` switches tab (mock); `2` filters to Tests group; screenshot `agent-work/shots/task-1-4.png`; full keybinding regression checklist passes.
- [ ] **Step 5: Commit** — `git commit -m "feat(web): finding interactions, project/category keys, shortcuts sync"`

### Task 1.5: Phase-1 visual review gate (owner checkpoint)

- [ ] **Step 1:** Playwright full flow screenshots (shell, expanded finding, filters, both projects) into `agent-work/shots/`.
- [ ] **Step 2:** Owner + reviewer agent look at screenshots against the spec §11 layout; UI polish fixes folded back as small commits in this task until owner says the look is right.
- [ ] **Step 3:** Commit any polish; tag phase done in `agent-work/PLAN-STATUS.md` (append `phase 1 done @ <sha>`).

---

# PHASE 2 — HTTP surface (fixture-backed)

### Task 2.1: Walkthrough types, store cache, dismissals

**Files:**
- Create: `internal/server/walkthrough.go`
- Create: `internal/server/walkthrough_test.go`
- Modify: `internal/server/server.go` (Store fields)

**Interfaces:**
- Produces:
```go
type Walkthrough struct { DiffHash, Backend, Model string; Risk Risk; Categories []Category; Files []FileEntry; Findings []FindingEntry; GeneratedAt time.Time; DurationMs int64; Truncated bool }
type Risk struct{ Level, Rationale string }
type Category struct{ Key, Label, Icon, Description string; Files []string }
type FileEntry struct{ Path, CategoryKey, Summary, Explanation string }
type FindingEntry struct{ ID, FilePath string; StartLine, EndLine int; Severity, Kind, Title, Body, Suggestion string }
func (s *Store) SetWalkthrough(projectID string, w Walkthrough)          // sets current + cache by hash
func (s *Store) Walkthrough(projectID, hash string) (Walkthrough, bool)  // hash=="" → current
func (s *Store) WalkthroughStatus(projectID string) string               // idle|running|scheduled|failed (engine sets; default idle)
func (s *Store) DismissFinding(projectID, fingerprint string, dismissed bool) bool
func (s *Store) DismissedFingerprints(projectID string) map[string]bool
func FindingFingerprint(f FindingEntry) string  // sha256(path|start|end|title)[:16]
```

- [ ] **Step 1: Failing test** — table test: `SetWalkthrough` twice with different hashes → both cached, `Walkthrough(id,"")` returns latest; LRU keeps 5 (insert 7, first 2 evicted); fingerprint stable across reorderings of the same finding; dismissal set/get round-trips; **fixture round-trip: unmarshal `internal/server/web/fixtures/walkthrough.json` into `Walkthrough` with zero errors and `Risk.Level == "medium"`**.
- [ ] **Step 2:** Run `go test ./internal/server/ -run Walkthrough` → FAIL (types missing).
- [ ] **Step 3: Implement** `walkthrough.go` (mutex-guarded maps on Store: `walkthroughs map[string]map[string]Walkthrough`, `walkthroughOrder map[string][]string`, `currentWalkthrough map[string]string`, `findingDismissals map[string]map[string]bool`). JSON tags exactly matching the fixture keys.
- [ ] **Step 4:** Tests pass; gate green; `gofmt`.
- [ ] **Step 5: Commit** `git commit -m "feat(server): walkthrough store with hash cache and dismissal fingerprints"`

### Task 2.2: Routes — projects list, walkthrough read, dismiss

**Files:**
- Modify: `internal/server/server.go` (route table + handlers)
- Modify: `internal/server/server_test.go`

**Interfaces:**
- Produces: `GET /api/projects` → `[{id, repo, repoPath, lastPing, dirty, walkthrough:{status,hash,risk}}]`; `GET /api/projects/{id}/walkthrough[?hash=]` → Walkthrough JSON + `dismissedFingerprints`; `PATCH /api/projects/{id}/findings/{fp}` body `{"dismissed":true}`.

- [ ] **Step 1: Failing tests** (httptest against existing test server pattern in `server_test.go`): projects list returns registered project; walkthrough returns seeded fixture; PATCH dismiss → reflected in `GET .../walkthrough` `dismissedFingerprints`; unknown project → 404.
- [ ] **Step 2:** Run → FAIL.
- [ ] **Step 3: Implement handlers** — reuse existing register/validation helpers (`NewProject`, `s.store`). Route registrations added next to existing `POST /api/projects`.
- [ ] **Step 4:** Tests pass; gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(server): projects list, walkthrough read, finding dismiss routes"`

### Task 2.3: Focus heartbeat + live poll enrichment + UI switches to real endpoints

**Files:**
- Modify: `internal/server/server.go`, `internal/server/server_test.go`
- Modify: `internal/server/web/app.js`

**Interfaces:**
- Produces: `GET /api/projects/{id}/live?focused=1` records `lastFocusedAt`; response adds `"walkthrough": {"status","hash","risk"}` and `"diffHash"`. Store: `func (s *Store) TouchFocus(projectID string)`, `func (s *Store) IsFocused(projectID string, ttl time.Duration) bool`.
- UI: `state.projects` refreshed by piggybacking `GET /api/projects` on the existing 2s poll cycle (every other tick); `focused=1` sent only while window focus + visible + tab selected (`focus`/`blur`/`visibilitychange` listeners set `state.windowFocused`).

- [ ] **Step 1: Failing test** — `TouchFocus` then `IsFocused(id, 5s)` true; without touch, false; live handler with `?focused=1` sets it; response JSON contains `walkthrough` + `diffHash`.
- [ ] **Step 2:** FAIL → **Step 3:** implement (per-project `lastFocusedAt map[string]time.Time`; diffHash = sha256 of rendered diff text in the existing live handler).
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: app.js** — replace mock fetches: non-mock boot = `GET /api/projects` → tabs; walkthrough via `GET /api/projects/{id}/walkthrough`; dismiss via PATCH; `?mock=1` path kept intact for demos. Analyze button POSTs `/analyze` → 501 tolerated (pill shows `unavailable` until Phase 4 wires the engine).
- [ ] **Step 6:** Manual: two CLI joins (`letsreview repoA`, `letsreview repoB`) → both tabs live, switching works, diff still renders; screenshot `agent-work/shots/task-2-3.png`.
- [ ] **Step 7: Commit** `git commit -m "feat(server,web): focus heartbeat, live walkthrough status, real-endpoint UI boot"`

---

# PHASE 3 — Agent runner + config

### Task 3.1: `internal/agent` — types, backends, fixture round-trip

**Files:**
- Create: `internal/agent/agent.go`, `internal/agent/backends.go`, `internal/agent/agent_test.go`, `internal/agent/backends_test.go`
- Modify: `go.mod`/`go.sum` only if needed here — TOML lands in Task 3.3.

**Interfaces:**
- Produces:
```go
package agent
type Walkthrough struct { /* identical fields/tags to server.Walkthrough — the canonical home; server aliases it */ }
type Backend interface {
    Name() string
    Available() bool
    Run(ctx context.Context, model, prompt string) (string, error)
}
func NewOpencode(execFn func(ctx, name string, args ...string) ([]byte, error)) Backend  // execFn injectable for tests; nil → real exec
func NewPi(execFn ...) Backend
func NewCodex(execFn ...) Backend
func DetectBackend(execFn ...) Backend  // opencode → pi → codex, first Available
```
`server.Walkthrough` becomes `type Walkthrough = agent.Walkthrough` (type alias — one definition, zero conversion).

- [ ] **Step 1: Failing tests:**
  - Command construction table (via injected execFn capturing args): opencode+model → `["run","--model","zai/glm-5.3-flash",prompt]`; opencode no model → `["run",prompt]`; pi → `["-p","-m",model,prompt]` / `["-p",prompt]`; codex → `["exec","-m",model,prompt]` / `["exec",prompt]`. Binary names `opencode`/`pi`/`codex`.
  - `Available()` true when execFn reports exit 0 for `--version`-style probe (use `opencode --version` equivalent per CLI: `opencode --version`, `pi --version`, `codex --version`).
  - **Fixture round-trip:** read `../server/web/fixtures/walkthrough.json`, unmarshal into `agent.Walkthrough`, assert `Findings[0].Severity == "critical"`.
- [ ] **Step 2:** FAIL → **Step 3:** implement (each backend ~30 lines; real execFn uses `exec.CommandContext`, `cmd.SysProcAttr` setpgid where supported so cancel kills the group — guard with `runtime.GOOS != "windows"`).
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(agent): one-shot backends for opencode, pi, codex"`

### Task 3.2: Prompt builder + output parser/validator

**Files:**
- Create: `internal/agent/prompt.go`, `internal/agent/parse.go`, `internal/agent/parse_test.go`

**Interfaces:**
- Produces:
```go
func BuildPrompt(diff string, globalStyle, repoStyle string, repoName string, stats map[string]int) string
func ParseWalkthrough(out string, files []gitdiff.File) (Walkthrough, error)
// rules: extract JSON (```json fence or first-{ → last-}); clamp finding lines to file bounds;
// drop findings whose FilePath is not in files; re-key IDs to FindingFingerprint-style sha;
// GeneratedAt/DurationMs set by caller.
```

- [ ] **Step 1: Failing tests (canned outputs):** valid JSON passes; fenced ```json passes; prose-wrapped JSON passes; garbage → error; finding with `endLine` beyond file → clamped to last line; finding on unknown file → dropped; IDs re-keyed (input IDs ignored, deterministic ours); severity outside enum → mapped: `critical|warning|nit|info` kept, else `info`; kind outside enum → `question`.
- [ ] **Step 2:** FAIL → **Step 3:** implement (`extractJSON`, `validate+clamp`, prompt template embedding the schema section from spec §5 verbatim + style blocks `## Style guidelines (personal)` / `## Style guidelines (project)` when non-empty).
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(agent): prompt builder and defensive walkthrough parser"`

### Task 3.3: Config resolution (TOML) + CLI flags + hot re-read

**Files:**
- Create: `internal/agent/config.go`, `internal/agent/config_test.go`
- Modify: `go.mod`, `go.sum` (add `github.com/BurntSushi/toml`), `main.go` (flags on root + `mcp`), `HANDBOOK.md` + `README.md` (CLI flags — doc sync rule)

**Interfaces:**
- Produces:
```go
type Config struct{ Agent, Model string; TimeoutSec, DebounceSec, MaxDiffKB int }
func Resolve(opts Options) Config  // Options{FlagAgent, FlagModel, EnvAgent, EnvModel, GlobalDir, RepoDir, execFn}
// precedence: flags > env > repo TOML > global TOML > DetectBackend default; TimeoutSec 120, DebounceSec 8, MaxDiffKB 150 defaults
func LoadStyleFiles(globalDir, repoDir string) (globalStyle, repoStyle string)
```

- [ ] **Step 1: Failing test** — precedence matrix over t.TempDir trees: flag beats env beats repo beats global; defaults when files absent; unknown `agent` value in TOML → error mentioning valid values; style files read in order global→repo with missing files tolerated as "".
- [ ] **Step 2:** FAIL → **Step 3:** implement (`os.UserHomeDir()` + `.letsreview`; TOML via BurntSushi; `exec.LookPath` probe for auto-detect).
- [ [ ] **Step 4:** Flags: root + mcp get `--agent`, `--model`, `--timeout int`, `--debounce int`; help text updated; HANDBOOK CLI Flags + README CLI section updated in the same commit (doc-sync rule).
- [ ] **Step 5:** Tests + gate green; `go.mod` diff contains exactly one new require.
- [ ] **Step 6: Commit** `git commit -m "feat(agent): .letsreview TOML config, precedence resolution, CLI flags"`

---

# PHASE 4 — Analysis engine

### Task 4.1: Engine state machine (fake backend + fake clock)

**Files:**
- Create: `internal/analysis/engine.go`, `internal/analysis/engine_test.go`

**Interfaces:**
- Produces:
```go
package analysis
type Engine struct{ /* store, backend factory, config source, per-project state */ }
func New(st *server.Store, resolveAgent func() (agent.Backend, agent.Config), diffFn func(projectID string) (string, []gitdiff.File, string)) *Engine
// diffFn returns (diffText, files, diffHash) — supplied by server's existing poll
func (e *Engine) DiffObserved(projectID, hash string)      // called every poll tick when hash != lastAnalyzed
func (e *Engine) FocusTick(projectID string)               // mirrors store.TouchFocus; schedules pending runs
func (e *Engine) Force(projectID string)                   // manual re-analyze; ignores focus + debounce
func (e *Engine) Shutdown()                                // cancel in-flight runs (process-group kill)
```

- [ ] **Step 1: Failing tests (fake clock, injected backend returning canned walkthrough):** table of scenarios —
  1. focused + hash change → debounce(8s) elapses → run → `SetWalkthrough` called, `walkthrough_updated` event published
  2. hash changes twice during debounce → single run (timer reset)
  3. change during run → pendingRun → second run after completion
  4. debounce fires unfocused → scheduled, no run; `FocusTick` → 2s later runs
  5. same hash twice → no run (cache)
  6. backend error → `analysis_failed` event, status failed; next DiffObserved retries
  7. Force runs immediately regardless of focus/debounce
  8. focus TTL: no FocusTick for 5s → IsFocused false → runs scheduled not started
- [ ] **Step 2:** FAIL → **Step 3:** implement per-project struct `{ state, lastHash, pendingRun, timer, cancel }` guarded by mutex; runs on goroutines with the resolved per-run config (hot re-read via `resolveAgent()` at run start).
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(analysis): focus-gated debounced walkthrough engine"`

### Task 4.2: Wire engine into server + analyze route + events

**Files:**
- Modify: `internal/server/server.go`, `internal/server/server_test.go`
- Modify: `internal/server/web/app.js` (analyze button live; `r` binding real)

**Interfaces:**
- Produces: engine singleton on Server; live poll calls `DiffObserved`; `POST /api/projects/{id}/analyze` → `Force` → `{"status":"forced"}`; events `walkthrough_updated`/`analysis_failed` flow to existing subscribers + `get_pending_events`.

- [ ] **Step 1: Failing tests:** analyze route 200 + status; `walkthrough_updated` event visible via events API after a fake-backend run (engine injected with fake in tests — server takes an optional engine interface for testability: `type Analyzer interface{ Force(string); DiffObserved(string,string); FocusTick(string) }`).
- [ ] **Step 2:** FAIL → **Step 3:** wire (engine constructed in `server.New` when an agent backend is available; if none on PATH → engine nil, analyze returns `{"status":"no-agent"}` and UI shows the persistent banner per spec §11).
- [ ] **Step 4:** Tests + gate green; **manual smoke**: `--agent opencode` on a scratch repo with a one-line change → walkthrough appears in UI within ~10s, finding renders, dismiss persists; screenshot `agent-work/shots/task-4-2.png`.
- [ ] **Step 5:** UI: analyze button + `r` POST the route; poll-driven pill updates (`walkthrough.status`); banner when `no-agent`.
- [ ] **Step 6: Commit** `git commit -m "feat(server): live analysis engine wiring with analyze route"`

### Task 4.3: Big-diff chunking + merge

**Files:**
- Create: `internal/analysis/chunk.go`
- Modify: `internal/analysis/engine_test.go`

**Interfaces:**
- Produces: `func chunkFiles(files []gitdiff.File, maxKB int) [][]gitdiff.File` (whole files until budget; single oversized file alone); engine: per-chunk parallel runs (cap 3) with a chunk-scoped prompt; merge = concat findings/files + one final cheap run over merged summaries for categories+risk; any skipped file sets `Truncated`.

- [ ] **Step 1: Failing tests:** chunking respects budget (table with KB math); 3-file mock split across chunks merges into one walkthrough with all findings; oversize lone file → own chunk; merge prompt contains only summaries (assert via captured prompt).
- [ ] **Step 2:** FAIL → **Step 3:** implement.
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(analysis): chunked analysis for large diffs with merge pass"`

---

# PHASE 5 — MCP read tools + doc sync

### Task 5.1: Four read tools + walkthroughStatus + events

**Files:**
- Modify: `internal/mcp/server.go`, `internal/mcp/server_test.go`

**Interfaces:**
- Produces tools (exact JSON schemas written in the code, mirroring existing tool style):
  - `list_projects` {} → projects array with `diffHash`, `stats`, `sessionCount`, `walkthrough{status,risk}`
  - `get_project_state` `{projectId|repoPath}` → state incl. finding counts by severity (post-dismissal), unresolved feedback count
  - `get_current_diff` `{projectId, mode?, baseRef?, headRef?}` → `{diffText, diffHash, stats}`
  - `get_walkthrough` `{projectId, severity?}` → full payload w/ dismissed filter
  - `request_code_review` result gains `"walkthroughStatus"`; subscription notifications `walkthrough_updated` / `analysis_failed` in `buildReviewNotification` switch.

- [ ] **Step 1: Failing tests:** each tool happy path via JSON-RPC harness in `server_test.go`; unknown project → tool error; severity filter drops non-matching; events reach a registered subscription.
- [ ] **Step 2:** FAIL → **Step 3:** implement (store reads only; no new state).
- [ ] **Step 4:** Tests + gate green.
- [ ] **Step 5: Commit** `git commit -m "feat(mcp): read tools for projects, diff, walkthrough, state"`

### Task 5.2: Doc sync (rule: all together)

**Files:**
- Modify: `internal/mcp/server.go` (descriptions final polish), `HANDBOOK.md`, `README.md`

- [ ] **Step 1:** HANDBOOK: MCP Tools section (10 tools now), HTTP API Summary (+6 routes incl. analyze), CLI Flags (+4 flags), web UI behavior section (walkthrough, findings, tabs, focus, keybindings table incl. new bindings).
- [ ] **Step 2:** README: MCP tools table + CLI section updated; no implementation detail (rule).
- [ ] **Step 3:** Cross-check: every tool in `tools/list` appears in both docs; every flag in `--help` appears in HANDBOOK.
- [ ] **Step 4:** Gate green; **Step 5: Commit** `git commit -m "docs: sync handbook and readme with revamp surface"`

---

# PHASE 6 — Polish (GLM 5.3-flash lane)

### Task 6.1: Degraded + empty states

**Files:**
- Modify: `internal/server/web/app.js`, `styles.css`

- [ ] **Step 1:** Pending → shimmer on walkthrough header; failed → red pill `failed — retry` (click = analyze); no-agent → persistent bottom banner "No agent CLI found — install opencode, pi, or codex, or pass --agent"; truncated → `⚠ truncated` chip beside risk badge; empty diff → friendly empty state in canvas column ("No changes in working tree").
- [ ] **Step 2:** Playwright each state (mock mode drives states via fixtures + query params `?mock=1&state=failed` etc.); screenshots to `agent-work/shots/`.
- [ ] **Step 3:** Gate + **Step 4: Commit** `git commit -m "feat(web): degraded and empty states for analysis"`

### Task 6.2: Legacy removal + final keybinding regression

**Files:**
- Modify: `internal/server/server.go` (delete un-scoped legacy routes), `internal/server/web/app.js` (delete URL-rewrite hack `path.replace("/api", ...)`), `internal/server/server_test.go`, `HANDBOOK.md`

- [ ] **Step 1:** Delete legacy routes (`GET/POST /api/sessions*`, `/api/live`, explain/feedback/explanations un-scoped variants) + their handlers + tests; UI api() targets project-scoped paths directly.
- [ ] **Step 2:** Full keybinding regression via Playwright: every binding in the shortcuts modal exercised; screenshots.
- [ ] **Step 3:** Gate green; **Step 4: Commit** `git commit -m "refactor: remove legacy un-scoped API routes and URL rewrite hack"`
- [ ] **Step 5:** Update `agent-work/PLAN-STATUS.md`: `phase 6 done — revamp complete @ <sha>`.

---

## Self-Review (done)

- **Spec coverage:** schema §5 → T1.1/T2.1/T3.1; runner §6 → T3.1/T3.2; engine §7 → T4.1–T4.3; config §8 → T3.3; MCP §9 → T5.1/T5.2; HTTP §10 → T2.2/T2.3/T4.2; UI §11 → T1.2–T1.5/T6.1/T6.2 (keybinding constraint in Global Constraints + regression steps); phases §12 order preserved (UI-first per owner); testing §13 embedded per task.
- **Placeholders:** none — every code step carries real content; UI steps carry exact DOM ids/state shapes/acceptance.
- **Type consistency:** `agent.Walkthrough` is canonical; `server.Walkthrough` is a type alias (T2.1→T3.1 migration noted in T3.1); fingerprints share one helper shape; route names identical between tasks and docs.
