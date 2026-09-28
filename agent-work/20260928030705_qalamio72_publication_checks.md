# QALAMIO-72 — Tighten candidate publication checks

## Context
Weak comments could pass the boundary; one trigger check rewarded the
literal "e.g."/"when " wording; duplicate detection leaned on title-word
prefixes.

## Todos
- [x] Trigger heuristic replaced with structured completeness: defects
      require a non-empty verification step; wording no longer matters
- [x] Duplicate identity: line-carrying candidates dedupe on verified
      anchor (kind|evidence|line); line-less (security/old-side) on
      verbatim normalized title — no word-prefix fingerprints
- [x] Corroboration merges on same kind + file + changed line (spans
      evidence ranges); differently phrased or differently located
      findings stay distinct
- [x] protectedControlRemoved kept as a justified conservative safety net
      (semantic property; over-drop costs only optional advice)
- [x] Table tests: verification requirement, concise-survival, cross-
      evidence same-line merge, distinct lines, normalized verbatim titles
- [x] go test ./..., go vet, go build — green

## Acceptance
Publication gate is deterministic on structured fields; formulaic wording
can neither slip a weak defect through nor fake/evade duplicate handling;
distinct problems are never merged.
