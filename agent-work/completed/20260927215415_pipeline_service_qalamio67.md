# pipeline_service_qalamio67

## Status: completed

## Context
QALAMIO-67 Phase 1: internal/server/pipeline.go (487 lines) mixed the HTTP
surface with snapshot reconstruction, stale provenance, layers-readiness and
the legacy artifact-dir fallback. Phase 2 will layer five-pass structs into
layergen; extracting the logic first keeps that change out of the server.

## Value Proposition
pipeline.go becomes endpoints-only; all pipeline logic lives in the new
internal/server/pipeline package (package pipeline) behind narrow injected
deps (consumer-side funcs), so Phase 2 can evolve reconstruction without
touching HTTP wiring and the service is unit-testable without a server.

## Alternatives considered (with trade-offs)
- Keep Server methods and test through the server: rejected — keeps the
  coupling and needs a full server harness per case.
- Export the helpers from server: rejected — grows the server package's
  public surface instead of shrinking it.

## Todos
- [x] New internal/server/pipeline package: Service with injected deps
      (Live, ListRuns, LatestRunArtifact, Template, RepoPath, DefaultOutDir,
      CurrentDiffHash); Snapshot fallback chain (live pipe → newest run row →
      persisted state → idle), runRowStatus, normalizePersistedPasses,
      WirePass (ex-layerPassState), MarkStale, LayersReady, StackArtifactDir.
- [x] internal/server/pipeline.go reduced to endpoints + thin delegation
      (WithPipelineOptions, StartPipeline, handlers, fileExists, wrappers);
      debug tracing moved with the logic behind the same
      LETSREVIEW_PIPELINE_DEBUG=1 opt-in (server keeps its own flag for the
      boot prune).
- [x] Callers updated mechanically: sse.go (4× Snapshot, 1× WirePass);
      stack.go untouched via thin Server wrappers (layersReadyFor,
      stackArtifactDir); currentDiffHash/stackFor take context.Context so the
      service dep can be a plain func (feedback_send.go, server.go callers
      pass r.Context()).
- [x] Server.Pipeline *pipeline.Service wired in initRunner next to the
      runner (no import cycle: the service package never imports server).
- [x] Tests: normalize test moved verbatim into the service package; new
      unit tests for the fallback chain, ready-row skip, stale marking
      (diff-hash + HEAD), layers readiness, legacy dir.
- [x] Gates: go test ./... -count=1, go vet ./..., go build ., gofmt — green.

## Acceptance Criteria
- pipeline.go contains ONLY endpoints/delegation/Option wiring — met.
- Behavior-preserving: identical HTTP responses, SSE payloads, tracing
  lines, stale semantics (existing server suite incl. stale/persisted/SSE/
  stack tests passes untouched) — met.
- Service package has unit tests; no cycle (package pipeline does not
  import server) — met.
- Single commit `refactor(server): pipeline logic into service package
  (QALAMIO-67)`; agent-work/ never staged — met.

## Notes
- No slog logger on the service: nothing in the moved logic logs via slog
  (tracing is fmt.Fprintf to stderr behind the debug flag), so a Log field
  would be dead weight.
- gitdiff.HeadCommit is imported directly by the service (not injected) —
  a git concern, not a server concern.
