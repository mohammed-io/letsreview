# pass_structs_qalamio67

## Status: completed (20260927221339)

## Context
Phase 2 of QALAMIO-67: the layergen pipeline engine still runs the five
passes as five `do*` methods on `Pipeline` (~1200 lines inside
generate.go). The passes behave very differently (grouping + tolerant
repair; prose + context staging; policy filters + corroboration; strict
anchors + corroboration; soft-fail diagrams), yet share no seam. Phase 1
(server service extraction, 200e503) is landed; tree is clean.

## Value Proposition
One `Pass` interface with five per-pass files: each pass encapsulates its
runner resolution, prompt construction, payload staging, decode/validate,
coverage emission, and outputs; titles/labels are data on the pass.
generate.go keeps orchestration, shared helpers, and types. Behavior
preserved byte-for-byte.

## Alternatives considered (with trade-offs)
- Pass structs holding a *Pipeline back-reference: couples registry
  construction to a live pipeline (nil landmines for the title registry).
- Small runEnv at construction: cannot carry the per-invocation stagedRun,
  which only exists once a run/retry stages inputs.
- Chosen: stateless pass strategy objects; Run(ctx, passEnv) receives the
  pipeline, staged workspace, and resolved runners. Registry-safe, no
  duplicated state.

## Todos
- [x] pass.go: Pass interface, passEnv, fivePasses registry, launchMsg
- [x] pass_layering.go (LayeringPass, ex-doLayers + layering prompt)
- [x] pass_describe.go (DescribePass, ex-doDescribe + context helpers)
- [x] pass_security.go (SecurityPass, ex-doSecurity + security prompt)
- [x] pass_review.go (ReviewPass, ex-doReview + review prompt)
- [x] pass_diagrams.go (DiagramsPass, ex-doDiagrams + diagrams prompt)
- [x] generate.go: drop five do* bodies; orchestrate via Pass in
      Run/Retry/RetryPass; prompts move with passes
- [x] status.go: passTitles dissolves into pass data; PassName.Title()
      delegates to registry; Pipeline.impls; NewPipeline builds both
- [x] Gates: GOCACHE=/private/tmp/letsreview-gocache go test ./... -count=1
      && go vet ./... && go build . ; gofmt clean
- [x] Fake-harness behavior spot check (states/timings/logs/inputs/
      coverage/retry) vs pre-refactor
- [x] Single commit; never stage AGENTS.md, docs/agents/, agent-work/

## Acceptance Criteria
- go test ./... -count=1, go vet ./..., go build . all green; gofmt clean
- Five pass struct files exist; generate.go has no do* bodies; Pass is the
  orchestration seam
- Behavior identical: pass outcomes, artifact bytes, state transitions,
  progress/log/inputs emission, retry semantics
- Single commit `refactor(layergen): five pass structs behind a Pass
  interface (QALAMIO-67)`; tree clean afterwards except user files

## Notes
Hard rules: Go stdlib first; STRICTLY behavior-preserving; tests may move
with their subject but assertions stay. p.pass(PassLayers) etc. resolve
impls; DiagramsPass.Run always reports nil (soft-fail) so orchestration
is uniform. Retry() never re-runs diagrams (pre-existing quirk, kept).
