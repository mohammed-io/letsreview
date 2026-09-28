# QALAMIO-75 — Findings anchor to the exact changed line

## Context
User-observed on a live review: findings rendered at the top of the file.
Root cause: new-side candidates without primaryLine fell back to the hunk
start line at mapping; UI placement honors the line it is given.

## Todos
- [x] applyPolicyFilters drops review-kind candidates citing new-side
      evidence without primaryLine, with an observable diagnostic (strict
      drop per user decision; never defaulted, never repaired)
- [x] mapReviewCandidates: hunk-start fallback removed; new-side anchors to
      the verified primaryLine, old-side to the insertion point, whole-file
      deletion keeps the documented top-of-file fallback
- [x] Fixtures updated (cannedReview, revCandidate carry exact lines)
- [x] Table tests: unanchored new-side drops with diagnostic; old-side
      survives without a line; security unaffected; mapping asserts the
      exact line; pipeline fixtures publish anchored findings
- [x] go test ./..., go vet, go build — green

## Acceptance
Every newly published review finding carries a host-verified exact line;
misplaced top-of-hunk anchors are structurally impossible for new output.
