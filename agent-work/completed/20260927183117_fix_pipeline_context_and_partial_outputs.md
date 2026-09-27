# fix_pipeline_context_and_partial_outputs

## Status: completed (20260927184140)

## Context

Large artifact sections exhaust the model diff budget before source. A failed describe pass prevents successful diagrams/findings from being persisted.

## Value Proposition

Useful code reaches the reviewers; successful sibling outputs remain visible after failures and restarts.

## Alternatives Considered

Increasing the budget still permits artifact starvation. Dropping generated files would hide changes. Prioritize source while retaining full metadata and explicit omission markers.

## Todos

- [x] Add failing regressions for source context allocation and failed-run output persistence.
- [x] Fix allocation, coverage reporting, and partial-output publication.
- [x] Remove the tracked temporary manual-export test and sync handbook.
- [x] Run regression tests, full tests, vet, build, and replay the captured diff.

## Acceptance Criteria

Source survives artifact-heavy diffs; omission coverage is explicit; diagrams/findings survive a sibling failure and server restart; required Go checks pass.
## Notes

Existing active tasks and user changes are unrelated and preserved. The fix was authorized directly by the user.

Validation: required go test ./..., go vet ./..., and go build . passed. Targeted race-detector tests passed. Exact 3.24 MB captured run replay supplies 72 summary sketches and code content for 56 app/src files; coverage is 77 full, 1 partial, 281 omitted. Independent review identified two publication races, both reproduced and fixed with regressions. Live server was not restarted or regenerated.
