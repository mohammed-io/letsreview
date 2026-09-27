# input_inspector_qalamio65

## Status: complete

## Context
QALAMIO-52 shipped CI-style pass logs: every harness invocation's stdout,
per pass. But the log shows only what the harness PRINTED — not what it
RECEIVED. Debugging a wrong-shaped or empty model answer requires seeing
the full rendered prompt, the exact command line, and the staged payload
files (QALAMIO-60 bootstrap moved the bulky payloads into staged files:
diff, evidence tables, layer contexts, legends).

## Value Proposition
Per-invocation input inspector: at every harness invocation's START, the
pipeline captures the rendered prompt, resolved command line (bin + argv +
dir), and all staged payload files with content (512 KiB cap + truncated
flag), persists them in SQLite (deduped per run by sha256), and serves them
via HTTP; the Pipeline page renders an Inputs collapsible above the stdout
pane. Inputs are queryable while the pass still runs — capture is
immutable once written.

## Alternatives considered (with trade-offs)
- Capture at invocation END: simpler ordering, but inputs are useless for
  debugging a pass that hangs — start-of-invocation wins (design decision).
- SSE frames for inputs: rejected — captures are immutable, the UI fetches
  on expand and re-polls while the pass runs.
- Storing file content inline in the files table: duplicates the same diff
  across security/review and retries; sha256 blob dedupe per run instead.

## Todos
- [x] layergen: Options.OnPassInputs + PassInvocation/PassInputFile types
- [x] layergen: pass-scoped staged-payload registry (mutex-guarded), 1-based
      per-pass invocation counters, snapshot+clear at invocation start
- [x] layergen: promptPayload threaded with pass name through all call sites
      (doLayers, doDescribe, doDiagrams, doSecurity, doReview,
      stageLayersLegend); second opinions capture under security-second /
      review-second
- [x] store: migration 0006 (pipeline_pass_inputs, pipeline_pass_input_files,
      pipeline_input_blobs; ON DELETE CASCADE) + AppendPassInputs /
      GetPassInputs
- [x] server: OnPassInputs wiring in StartPipeline (retries reuse the
      pipeline's callbacks, so retried attempts land under the same run row)
- [x] server: GET .../change-stack/pipeline/inputs?pass=<name> endpoint +
      route, same validation shape as the log endpoint
- [x] web: usePassInputs hook + keys.passInputs; Inputs collapsible in
      PassLogPane (collapsed by default, count + size summary, Prompt /
      payload-file / Command-line blocks, copy buttons, truncated badge)
- [x] HANDBOOK: Input inspector section + both API lists
- [x] tests: layergen registry/capture/second-opinion/argv; store round-trip
      dedupe cascade; server endpoint round-trip + capture-at-start
- [x] gates: go test ./... -count=1, go vet ./..., go build .,
      cd internal/server/web && npm run build
- [x] browser verification (chrome-devtools) with a slow fake agy harness

## Acceptance Criteria
- Every harness invocation's inputs captured at start, persisted, queryable
  mid-run (server test + live curl during the demo run)
- Parallel-tier passes never cross-contaminate staged payloads (layergen test)
- Inputs cascade with run deletion (retention); survive restarts (store)
- UI shows the collapsible in all pass states with copyable blocks
  (screenshots: layers done, security done, all-green run)

## Verification
- go test ./... -count=1 → all green (34s)
- go vet ./... && go build . → green; npm run build → green
- Live demo: throwaway repo + /tmp fake-agy-slow script (basename contains
  "agy"), fresh DB, server on 127.0.0.1:8737, all 5 passes done;
  Inputs expanded via chrome-devtools with Prompt/file/Command-line blocks
  and copy buttons visible; screenshots taken; scratch removed.
