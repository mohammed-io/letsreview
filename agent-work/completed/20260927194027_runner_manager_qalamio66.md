# runner_manager_qalamio66

## Status: completed (20260927200147)

## Context
QALAMIO-66: `internal/server/pipeline.go` (~984 lines) mixes HTTP handling with the
pipeline run state machine (admission, lifecycle maps, run-row writes, retry, shutdown).
Extract a `internal/runner` package (`Manager`, `NewManager(deps)`) so the server keeps
only thin handlers, snapshot/restart reconstruction, SSE and cache concerns. Strictly
behavior-preserving: identical HTTP responses/status codes, SSE sequence/payloads, DB
rows/timestamps, shutdown ordering.

## Value Proposition
Server package slims to HTTP concerns; the run lifecycle becomes an independently
unit-testable component with a narrow consumer-side store interface (no raw SQL in
server), enabling future lifecycle work without dragging the HTTP surface along.

## Alternatives considered (with trade-offs)
- Keep methods on Server and split files within internal/server — no package boundary,
  tests still need a full server; rejected (spec wants a package).
- Manager receives *store.DB concretely — couples runner to the whole store; rejected
  (spec: narrow consumer-side interface).
- Move project lookup/default filling out of admission — changes reserve-then-lookup
  ordering (invalid-project start would no longer reserve the slot); rejected
  (behavior contract), Manager resolves project via injected lookup inside admission.

## Todos
- [x] store: GetRawOutput/SetRawOutput methods (replace raw SQL in server)
- [x] runner: runner.go — Manager, Deps, StartSpec/StartResult, admission, lifecycle
      maps, CancelAll/Wait/CancelAllAndWait/CancelProject, Live/Running accessors
- [x] runner: record.go — row state machine, output bounding, artifacts, skips,
      callbacks (OnPassCurrent/OnPass/OnLogAppended/OnRunDone/OnRetryDone/OnSkipped)
- [x] runner: retry.go — RetryFrom/RetryPass with typed busy errors, runRetry
- [x] server: delete moved fields/methods; wire Manager in New/NewWithStore; thin
      StartPipeline + retry/stop handlers; ssePipeIsCurrent via Runner
- [x] tests: mechanical server test adjustments (lifecycle/sse/pipeline/prune/artifacts)
- [x] tests: new runner unit tests (admission, retry outcomes, bounding, prune
      injection, callback order, terminal idempotency, closed-DB tolerance)
- [x] gates: go test ./... -count=1, go vet ./..., go build .
- [x] behavior spot check: binary + fake harness (agy script), retry/SSE/stop via curl
- [x] commit `refactor(server): extract pipeline run manager (QALAMIO-66)` (never stage
      AGENTS.md, docs/agents/, agent-work/)

## Acceptance Criteria
- go test ./... -count=1 / go vet ./... / go build . all green
- New runner unit tests pass; server suite unchanged except mechanical access fixes
- Behavior spot check shows identical pipeline endpoint, SSE and stop behavior
- Exactly one commit with the required message; tree clean afterwards

## Notes
Design settled with user (see ticket). Manager fires callbacks at exactly the points
the old code published SSE; cache eviction wired via OnPassCurrent (pre-mirror, current
pipe only). Deps: Store (narrow iface), Log, Prune, Project lookup, BaseRef,
DefaultOutDir. Shutdown ordering preserved: CancelAll → HTTP drain → Wait.
