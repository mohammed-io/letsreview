# QALAMIO-70 — Rewrite code-review prompt for concise, demonstrated findings

## Context
The review template was verbose/checklist-driven; a plausible issue could be
published without a demonstrated reachable failure, and simplifications
diluted the defect feed.

## Todos
- [x] Rewrite review.txt as a compact PUBLICATION RULE rubric (trigger, cause,
      impact, evidence, fix) with falsification-before-publish and explicit
      exclusions; no defect-type catalogue, no product-specific examples
- [x] Keep candidate schema, evidence rules, primaryLine semantics, confidence
      levels, explicit empty marker, simplification cap + protected controls
- [x] Seam tests: TestReviewPromptCarriesPublicationRubric (rubric + contract
      markers, no catalogue regression); TestReviewPassPublishesValidEmptyResult
      (explicit empty result succeeds, publishes empty findings/concerns)
- [x] Template marker in TestOnPassInputsCapturesSecondOpinion updated
- [x] go test ./..., go vet ./..., go build . — green

## Acceptance
Template 5068B -> 4119B (schema + input tail pinned by contract); rubric
requires demonstrated trigger/cause/impact/evidence/fix; valid empty result
publishes a clean review end-to-end.
