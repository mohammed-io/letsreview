# canvas_container_fit_qalamio63

## Status: completed (20260927201232)

## Context
QALAMIO-63: the canvas diff renderer sizes its element to the painted CONTENT
width in unified mode, so long lines widen the canvas past the card and the
pane sprouts a horizontal scrollbar (split mode already truncates at the
column edge). The renderer must fit its container: canvas + DPR-aware backing
store track the card body's clientWidth, the page only ever scrolls
vertically, split is exactly 50/50 with the divider at the midpoint, and a
ResizeObserver re-measures + repaints on resize.

## Value Proposition
Diff cards read like the rest of the UI — no sideways scrolling to chase a
500-char line; geometry stays correct at any card width, and split columns
never go stale after a resize.

## Alternatives considered (with trade-offs)
- Keep content-sized canvas + scroll the pane horizontally — the ticket kills
  this; horizontal scroll on every long line.
- Soft-wrap long lines at the container edge — changes the 1-row-per-line
  virtualization model (height-only math) and line-number anchoring; rejected.
- CSS-only (`max-width: 100%` on the canvas) — squashes the bitmap instead of
  re-deriving geometry; the paint pass must own the width.

## Todos
- [x] rows.ts: measureRows(rows, availWidth) — contentWidth = container width
      (gutter floor); splitMid = exact midpoint; drop maxCols scan +
      MAX_CONTENT_WIDTH/CODE_PAD_R
- [x] DiffCanvas.tsx: containerW state + remeasure() (spacer clientWidth),
      pre-paint layout measure, ResizeObserver on spacer, resize fallback
- [x] DiffCanvas.tsx: pane overflow-hidden (no x-scroll); canvas width 100%,
      backing sized from clientWidth × dpr
- [x] DiffCanvas.tsx: unified code column paints via paintCode — truncation +
      token-run clipping at the container edge (split already clipped)
- [x] Verify hit zones/anchors/jump follow recomputed geometry
- [x] HANDBOOK.md canvas section: truncation replaces horizontal scroll;
      split stays exact 50/50
- [x] Browser-verify (chrome-devtools MCP): long line → scrollWidth ===
      clientWidth in BOTH modes; split 50/50 geometry; resize repaints with
      working anchors (click → composer); ?bigdiff perf unchanged
- [x] Gates: tsc -b && npm run build; go build .; go test ./... -count=1;
      go vet ./...
- [x] Commit `fix(web): diff canvas fits container width (QALAMIO-63)` (never
      stage AGENTS.md, docs/agents/, agent-work/)

## Acceptance Criteria
- Zero horizontal scroll in unified and split with a 500+ char line visible
  (scrollWidth === clientWidth on the scroll container)
- Split is exactly 50/50 at any card width: divider at midpoint, equal code
  budgets either side; no stale columns after resize
- Resizing repaints at the new width; anchors/hit zones still open the
  composer after resize
- No perf regression on ?bigdiff (fast first paint, smooth scroll)
- HANDBOOK updated; gates green; exactly one commit with the required message

## Notes
Virtualization is height-only — spacer/vertical model untouched.
