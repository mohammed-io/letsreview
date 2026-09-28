# QALAMIO-73 — Findings easier to scan and navigate in the review UI

## Context
Findings were a title+detail block; reviewers could not quickly judge
location/severity or jump to the diff context. Implemented by a parallel
agent; integrated and doc-synced by the parent session.

## Todos
- [x] Location/severity hierarchy: severity word, kind chip, file+line
      (or "entire file"), title, clamped lead (blocks.tsx)
- [x] Code-context preview from parsed diff only — never fabricated
      (finding-context.ts); per-finding diffs cached via existing endpoint
- [x] Progressive disclosure: Details toggle with detail, suggested
      changes, verification, labels, id
- [x] Navigation: overview location buttons jump to files view
      ?file=<path>&line=<n>; canvas centers + flashes row; back returns
- [x] Simplifications as separate blue Informational cards after defects
- [x] Keyboard access: real buttons, focus rings, aria labels (verified
      via chrome-devtools: Tab/:focus-visible/Enter toggles)
- [x] Empty states: pipeline banner (generating/failed/retry) +
      zero-findings coverage hint — never reads as a clean bill
- [x] Responsive at 760px; long paths truncate with tooltip
- [x] SPA build green; go test/vet/build green; HANDBOOK Review Findings
      section rewritten to match

## Acceptance
Browser-verified end-to-end with real data on a DB copy (screenshots in
'/Users/mohammed/.omp/agent/sessions/-Projects-code-review-assistant/2026-09-28T02-39-28-304Z_01a0e5e1-b030-74ae-9d4f-abd34117a8ca/FindingsUI.md' report; Linear QALAMIO-73 closing comment).
