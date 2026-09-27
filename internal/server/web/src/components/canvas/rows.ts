// Flat row model for the canvas diff renderer. parseUnifiedDiff's sections
// are rebuilt into one dense array where every row — changed line, context
// line, or collapsed bar — occupies exactly one fixed-height slot, so the
// canvas can paint any window with pure arithmetic and the spacer div can
// size the native scrollbar as rows.length × lineHeight.
import type { DiffRow, DiffSection } from "../../types";

export type CanvasRowKind = "ctx" | "add" | "del" | "collapsed";

export interface CanvasRow {
  /** Slot offset from the top of the diff: y === index × lineHeight. */
  y: number;
  kind: CanvasRowKind;
  oldNo: number;
  newNo: number;
  /** Code text with tabs expanded to 8-column stops (canvas won't). */
  text: string;
  /** collapsed rows: how many unmodified lines the bar stands for. */
  count: number;
  /** Index into the source DiffSection[] this row came from. */
  sectionIndex: number;
  /**
   * Split mode (QALAMIO-51): the RIGHT (new-side) cell. The row's own
   * kind/oldNo/text describe the LEFT (old-side) cell. Absent in unified
   * mode; ctx pairs carry both texts, empty half-sides use kind "empty".
   */
  right?: { kind: CanvasRowKind | "empty"; newNo: number; oldNo: number; text: string };
}

/** Fixed line height: matches the DOM renderer's leading-[22px]. */
export const LINE_HEIGHT = 22;

/** Matches tailwind's font-mono stack; canvas sizes are built from it. */
export const MONO_STACK =
  'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace';

/** 13px code font — the canvas paints code with this. */
const MONO_FONT = `13px ${MONO_STACK}`;

// Design tokens mirrored from tailwind.config.js (diff / ink / txt scales) —
// the canvas cannot read Tailwind classes, so the values live here once.
export const COLORS = {
  bg: "#131316", // bg of the diff card body (ink-900)
  code: "#c9d1d9", // code text color (the old DOM row cell's #c9d1d9)
  gutter: "#6e7681", // line-number text color
  addBg: "#12271a", // diff-addBg
  addBar: "#3fb970", // diff-addBar
  addMarker: "#7ee2a8", // diff-addTxt
  delBg: "#2b1618", // diff-delBg
  delBar: "#e5534b", // diff-delBar
  delMarker: "#f1998f", // diff-delTxt
  collapsedBg: "#17171a", // ink-850 (CollapsedBar bg)
  collapsedBorder: "#26262b", // ink-700 (CollapsedBar border-y)
  collapsedText: "#8b8b94", // txt-lo
  collapsedFaint: "#6b6b74", // txt-faint (chevron)
  cursorBar: "#58a6ff", // keyboard cursor inset bar
  cursorTint: "rgba(88, 166, 255, 0.16)",
  rangeTint: "rgba(88, 166, 255, 0.07)", // shift-selection rows
} as const;

/** Expand tabs to the next 8-column stop, like `pre` rendering. */
export function expandTabs(text: string, tabSize = 8): string {
  if (!text.includes("\t")) return text;
  let out = "";
  let col = 0;
  for (const ch of text) {
    if (ch === "\t") {
      const next = col + (tabSize - (col % tabSize));
      out += " ".repeat(next - col);
      col = next;
    } else {
      out += ch;
      col++;
    }
  }
  return out;
}

let charWidthCache: number | null = null;

/** Width of one monospace cell, measured once per session via canvas. */
export function charWidth(): number {
  if (charWidthCache != null) return charWidthCache;
  const canvas = document.createElement("canvas");
  const ctx = canvas.getContext("2d");
  if (ctx) {
    ctx.font = MONO_FONT;
    charWidthCache = ctx.measureText("M").width || 7.8;
  } else {
    charWidthCache = 7.8; // Menlo 13px advance — unreachable in practice
  }
  return charWidthCache;
}

/** Drop the cached cell width (web font finished loading after first use). */
export function invalidateCharWidth(): void {
  charWidthCache = null;
}

export interface RowMetrics {
  rows: CanvasRow[];
  /** Fixed per-row height. */
  lineHeight: number;
  /** Total scrollable height: rows.length × lineHeight. */
  totalHeight: number;
  /** Left inset of the code column (gutter width). */
  gutterWidth: number;
  /** Right edge x of the old-number column. */
  oldNumRight: number;
  /** Right edge x of the new-number column. */
  newNumRight: number;
  /** x of the +/-/space marker column. */
  markerX: number;
  /** Painted width: the container's clientWidth (QALAMIO-63) — the canvas
   * never outgrows its card, so nothing scrolls horizontally. */
  contentWidth: number;
  /** Split mode (QALAMIO-51): x of the old/new divider; 0 in unified. */
  splitMid: number;
  /** Code column budget in px (QALAMIO-64): min(container − gutter,
   * 120 chars + the continuation-marker cell). Both split columns share it;
   * a narrower column edge truncates earlier. */
  codeBudget: number;
}

const GUTTER_PAD_L = 8;
const MIN_DIGITS = 3;
/**
 * Rendered code stops after the first MAX_CODE_COLS characters (QALAMIO-64).
 * The code column budget is `min(containerWidth − gutter, 120 × charWidth)`:
 * 120 is the ceiling — a narrow card truncates earlier at the column edge
 * (QALAMIO-63), a wide card caps the code area at 120ch instead of
 * stretching. The cap feeds the same metrics pass as the split 50/50 math
 * (one width model, no per-mode constants); paintCode drops text and token
 * runs past it and paints a faint ⋯ continuation marker in the reserved
 * padding cell.
 */
export const MAX_CODE_COLS = 120;

/**
 * Measure gutter columns against the container width (QALAMIO-63). The
 * canvas always fits its card: `availWidth` is the card body's clientWidth
 * and lines truncate at the column edge in both modes, so the page only
 * ever scrolls vertically.
 */
export function measureRows(rows: CanvasRow[], availWidth: number): RowMetrics {
  const cw = charWidth();
  let digits = MIN_DIGITS;
  const split = rows.length > 0 && rows[0].right !== undefined;
  for (const r of rows) {
    const d = String(Math.max(r.oldNo, r.newNo, r.right?.newNo ?? 0)).length;
    if (d > digits) digits = d;
  }
  const oldNumRight = GUTTER_PAD_L + digits * cw;
  const newNumRight = oldNumRight + (digits + 1) * cw;
  const markerX = newNumRight + cw * 0.5;
  const gutterWidth = markerX + cw * 1.5;
  // The floor keeps the gutter + a sliver of code paintable on absurdly
  // narrow containers; normally this equals the container width exactly.
  const contentWidth = Math.max(Math.ceil(availWidth), Math.ceil(gutterWidth + 40));
  // Split mode (QALAMIO-51): the divider sits at the exact horizontal
  // midpoint, so both code columns get the same budget (container width
  // minus their gutter share); long lines truncate at the column edge.
  const splitMid = split ? Math.round(contentWidth / 2) : 0;
  // Code column budget (QALAMIO-64): the 120-char ceiling in px. One extra
  // cell of headroom keeps paintCode's edge-padding slot — where the ⋯
  // continuation marker paints — inside the budget when the cap binds.
  const codeBudget = Math.min(contentWidth - gutterWidth, (MAX_CODE_COLS + 1) * cw);
  return {
    rows,
    lineHeight: LINE_HEIGHT,
    totalHeight: rows.length * LINE_HEIGHT,
    gutterWidth,
    oldNumRight,
    newNumRight,
    markerX,
    contentWidth,
    splitMid,
    codeBudget,
  };
}

/** Flatten parseUnifiedDiff sections into the paint-ready row model. */
export function buildCanvasRows(sections: DiffSection[], mode: "unified" | "split" = "unified"): CanvasRow[] {
  const rows: CanvasRow[] = [];
  for (let si = 0; si < sections.length; si++) {
    const section = sections[si];
    if (section.type === "collapsed") {
      rows.push({
        y: rows.length * LINE_HEIGHT,
        kind: "collapsed",
        oldNo: 0,
        newNo: 0,
        text: "",
        count: section.count,
        sectionIndex: si,
      });
      continue;
    }
    if (mode === "unified") {
      for (const row of section.rows) {
        rows.push({
          y: rows.length * LINE_HEIGHT,
          kind: row.type,
          oldNo: row.type === "ctx" || row.type === "del" ? row.oldNo : 0,
          newNo: row.type === "ctx" || row.type === "add" ? row.newNo : 0,
          text: expandTabs(
            row.type === "add" ? row.newCode : row.type === "del" ? row.oldCode : row.oldCode,
          ),
          count: 0,
          sectionIndex: si,
        });
      }
      continue;
    }
    // Split pairing (QALAMIO-51): consecutive dels align index-wise with
    // consecutive adds; the shorter run gets empty filler cells; context
    // rows pair 1:1.
    let dels: DiffRow[] = [];
    let adds: DiffRow[] = [];
    const flush = () => {
      const len = Math.max(dels.length, adds.length);
      for (let i = 0; i < len; i++) {
        const d: DiffRow | undefined = dels[i];
        const a: DiffRow | undefined = adds[i];
        const del = d?.type === "del" ? d : undefined;
        const add = a?.type === "add" ? a : undefined;
        rows.push({
          y: rows.length * LINE_HEIGHT,
          kind: del ? "del" : "add",
          oldNo: del ? del.oldNo : 0,
          newNo: add ? add.newNo : 0,
          text: del ? expandTabs(del.oldCode) : "",
          count: 0,
          sectionIndex: si,
          right: {
            kind: add ? "add" : "empty",
            newNo: add ? add.newNo : 0,
            oldNo: 0,
            text: add ? expandTabs(add.newCode) : "",
          },
        });
      }
      dels = [];
      adds = [];
    };
    for (const row of section.rows) {
      if (row.type === "del") {
        if (adds.length > 0) flush();
        dels.push(row);
      } else if (row.type === "add") {
        adds.push(row);
      } else {
        flush();
        rows.push({
          y: rows.length * LINE_HEIGHT,
          kind: "ctx",
          oldNo: row.oldNo,
          newNo: row.newNo,
          text: expandTabs(row.oldCode),
          count: 0,
          sectionIndex: si,
          right: { kind: "ctx", newNo: row.newNo, oldNo: 0, text: expandTabs(row.newCode) },
        });
      }
    }
    flush();
  }
  return rows;
}
