# remove_security_review_batching

## Status: completed (20260927164525)

## Context

Security and review sliced the bounded diff into ≤96 KiB / ≤100-file
batches and ran one harness invocation per batch, concatenating per-batch
candidate JSONs. The user decided the slicing goes: each pass is now one
invocation over the whole diff, delivered QALAMIO-60 style — the diff and
the evidence table staged as files in the private run dir, referenced via
@-paths (agy) or inline (other harnesses), alongside the layering results
(layers legend).

## Value Proposition

Fewer model calls (1 per pass instead of N per pass), simpler pass flow,
no batch-progress noise. Trade-off accepted by the user: the model sees
the whole (bounded, ≤512 KiB) diff in one call.

## Alternatives considered (with trade-offs)

- Parallelize batches instead of removing them: keeps small prompts and
  cuts wall time, but retains the slicing complexity and multi-call merge
  paths — user chose the simpler model.

## Todos

- [x] stagedRun: Batches/analysisBatch → single DiffText; stageInputsFromRaw
      drops the batch stager
- [x] doSecurity/doReview: single invocation (security.diff / review.diff
      plus one full evidence table per pass)
- [x] delete stageAnalysisBatches, its constants, and sliceReviewContext
- [x] stale comments (bootstrap, layercontext, validate) + zz diagnostic test
- [x] full layergen suite green

## Acceptance Criteria

- [x] go build/vet/test green; no batch symbols remain repo-wide
- [x] committed (19b1937)

## Notes

- BoundDiff still caps the staged diff (512 KiB total / 64 KiB per file);
  elisions are marked in place, so the single call stays bounded.
- Non-agy harnesses receive diff+evidence inline (promptPayload behavior
  unchanged); a 512 KiB inline prompt is a harness concern, not ours.
