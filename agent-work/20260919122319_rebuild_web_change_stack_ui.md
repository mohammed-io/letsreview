# rebuild_web_change_stack_ui

## Status: complete

## Context

The repo contains `coderabit-change-stack-ui-clone/`, a frontend-only clone of the
CodeRabbit "change stack" review UI (overview page, per-layer diffs with diagrams,
blast-radius graph, file-level diff view). The current letsreview web UI
(`internal/server/web/src/*.jsx`) is an older mock-mode SPA whose live wiring never
landed. We are rebuilding the letsreview web UI using the clone's UI, so letsreview
gets the change-stack look and behavior.

Key clone behavior to preserve: layers are received from JSON via
`GET /api/change-stack/layers/:id` (plus `/overview`), with a bundled-data fallback;
rendering must stay identical to the clone.

Decisions confirmed with the user:
1. Data source: Go serves the live repo diff (Go-side section builder) merged with
   optional layer groupings/findings from a JSON file (CLI flag); fallback to a
   single "All changes" layer when no JSON exists.
2. Feedback loop stays fully wired: line comments via the existing feedback API,
   resolve, submit-review (unresolved comments only) to the MCP agent.
3. Old UI is replaced entirely (src/*.jsx and legacy/ removed).
4. Hash routes are per project (`#/project/<id>/...`), no fake GitHub-PR paths.
5. `--base <ref>` reviews a branch range (e.g. `main...HEAD`) instead of the
   working tree; applies to the change stack and live diff.

## Value Proposition

letsreview gets a production-quality, reviewer-focused change-stack UI (layers,
diagrams, blast radius, per-file diffs) driven by the live working-tree diff, while
keeping the human-in-the-loop review flow that feeds the MCP agent.

## Alternatives Considered

- Keep the old JSX app and reskin it — rejected: the change-stack UI is a different
  information architecture (layers/routes/diagrams), not a reskin.
- Node pipeline generates the JSON at runtime — rejected for runtime (no network AI
  by default); instead the JSON is an optional input file, produced offline by the
  clone's pipeline scripts.
- Keep both UIs temporarily — rejected by user; old UI is dead code once the new one
  ships.

## Todos

- [x] Go: `internal/changestack` package — types + section builder from gitdiff.File
      (port of parse-diff.mjs) + merge with layers/findings JSON + fallback layer
- [x] Go: server endpoints `/api/projects/{id}/change-stack/{overview,layers,layers/:id,blast}`
      with raw-diff-hash caching; `--layers-json` / `--findings-json` CLI flags
- [x] Go: tests for section builder, merge, fallback, endpoints
- [x] Web: port clone app into internal/server/web (TS app, tailwind, xyflow),
      API-backed data layer with bundled demo fallback, feedback wiring
      (composer, inline comments, resolve, submit review)
- [x] Web: delete old UI (src/*.jsx, legacy/, mock fixtures), build dist
- [x] Go: `--base <ref>` branch-range review (gitdiff head-less refs, server
      option, changestack RepoMeta.BaseRef, branch-compare label)
- [x] Web: inline findings — all findings ride the stack (`findings` field),
      FindingBlock renders under the exact reported line in layer + files views,
      header count chips, overview card lists findings and links each to its file
- [x] Go: file-based findings rollup (layer counts follow where the file actually
      landed; findings whose file left the diff are dropped) + `Cache-Control:
      no-cache` on the SPA shell
- [x] Verify: go test/vet/build, npm build, chrome-devtools check of overview,
      layer files/diagrams, blast radius, comment + resolve + submit flow,
      live run against qalamio/ooom `main...HEAD` with real layers/findings JSON
- [x] Docs: HANDBOOK.md (web UI, routes, findings, HTTP API, CLI flags), README.md

## Acceptance Criteria

- `letsreview <repo>` serves the change-stack UI embedded in the binary; live diff
  renders as layers (single "All changes" layer without JSON input).
- With `--layers-json`, layers/groupings/summaries render as in the clone; layer
  JSON is fetched via `/api/projects/{id}/change-stack/layers/:id` like the clone.
- Comment on a line, resolve it, submit review — all work against the in-memory
  server and appear in the agent payload (unresolved only).
- go test ./... / go vet ./... / go build . pass; npm run build passes.
- Docs updated in sync (HANDBOOK.md, README.md).

## Notes

- Clone files of interest: src/lib/layer-api.ts (fetch+fallback),
  vite.config.ts (changeStackApi plugin — the endpoint contract),
  scripts/build-data-real.mjs (merge pipeline), src/types.ts (domain types).
- Keep house rule from the clone: no useEffect for data; useSyncExternalStore pattern.
- AGENTS.md: verify UI only with chrome-devtools MCP; never Playwright scripts.
- Verified live on qalamio/ooom branch `mohd/changes` (`--base main...HEAD`):
  12 real layers + auto "Additional changes" layer for the 213 files the branch
  added after the snapshot; 14 findings inline (anchored under exact lines);
  rollup counts match rendered blocks per layer.
- Findings `layerId` in the JSON can drift from the live grouping; the UI resolves
  the real layer by file path (overview card jump), and Go rolls up by file.
- Follow-up (user request): the layering pipeline is now part of the app —
  `internal/layergen` (Go port of the clone's generate-layers.ts; prompts embedded,
  runner exec agy/opencode2, JSON-fence extraction, schema validation) exposed as
  `letsreview layers <repo>` and `letsreview <repo> --generate-layers`. Verified
  end to end on this repo: artifacts land in ~/.local/share/letsreview/layers/<id>/
  (outside the repo so they never join their own diff).
