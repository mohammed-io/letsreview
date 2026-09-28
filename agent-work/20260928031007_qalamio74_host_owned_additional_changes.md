# QALAMIO-74 — Host-owned Additional changes layer

## Context
User-observed: the "Additional changes" section vanished because its
existence depended on the model emitting a catch-all. Per spec (seams and
semantics confirmed with the user): single normalization seam at stack
assembly; section present only when it has files.

## Todos
- [x] normalizeAdditionalLayers replaces sinkCatchAllLayers: at most one
      host-titled catch-all (case/space variants collapsed), model catch-all
      files + uncovered files merged deduplicated by path, dead last below
      the git-ignored alert, dropped when empty
- [x] Layering prompt: host owns the section; model keeps semantic
      housekeeping routing; emission-dependency wording removed
- [x] Build-seam table tests: variant+uncovered merge last; created from
      uncovered; empty dropped; multiple variants deduped; alert ordering
- [x] HANDBOOK grouping section documents the guarantee
- [x] go test ./..., go vet, go build — green

## Acceptance
Section existence/contents/placement are deterministic host behavior;
model compliance no longer decides whether reviewers see the catch-all.
