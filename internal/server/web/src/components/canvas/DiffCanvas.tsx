import {
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import type { DiffSection, ReviewFinding } from "../../types";
import {
  FileHighlightProvider,
  isGpuBroken,
  useFileHighlight,
} from "../../lib/gpu-highlight";
import { CommentBlock, FindingBlock, type CommentDisplay } from "../../pages/layer/blocks";
import {
  COLORS,
  LINE_HEIGHT,
  MONO_STACK,
  charWidth,
  measureRows,
  invalidateCharWidth,
  type CanvasRow,
  type RowMetrics,
} from "./rows";
import { planRowRuns, type CodeRun } from "./spans";
import {
  registerCanvasRows,
  selectionRangeFor,
  useCanvasSelection,
  type Selection,
} from "./selection";
import { BIGDIFF_MODE } from "./bigdiff";

// ---------- canvas diff view ----------
//
// One <canvas> per file card paints only the rows intersecting the visible
// window; a spacer div sized rows.length × lineHeight keeps the native
// scrollbar honest. The canvas pane is position:sticky inside the spacer, so
// it pins to the scrolling container with zero main-thread work per scroll
// frame — only the canvas repaint (rAF-aligned) and, when the window slides
// past the overscan, a small overlay re-render.
//
// The canvas fills its card: the element and its DPR-aware backing store
// track the card body's clientWidth (ResizeObserver-driven, QALAMIO-63), so
// the page only ever scrolls vertically. Long lines truncate at the column
// edge — in split mode at the divider, in unified mode at the right edge —
// and never render past the first 120 characters (QALAMIO-64): a faint ⋯
// continuation marker paints after the last visible char.
//
// Rows paint with gpu-lexer token colors: whole-file old/new text is rebuilt
// from the diff sections and parsed while the rows are already on screen in
// plain mono; the colored runs swap in when the parse resolves (regex
// tokenizer fallback when WebGPU is unavailable).
//
// Interactivity lives in a DOM overlay: transparent hit rows (carrying
// data-kbd-file/-line/-kind so the click flows keep working) plus
// comment/finding/composer panels pinned under their anchor rows. Panels are
// plain DOM in spacer coordinates — they scroll natively and never clip.
// Keyboard cursor + shift-selection tint live in the selection store and are
// painted onto the canvas, so they survive rows leaving the painted window.

const OVERSCAN_ROWS = 30;
/** How far outside the painted window anchored blocks still render. */
const BLOCK_LOOKBACK = 12;
/** Monospace gutter/label size (12px, like the old row number cells). */
const NUM_FONT = `12px ${MONO_STACK}`;
const CODE_FONT = `13px ${MONO_STACK}`;
/** DOM comment spans render italic; match them for comment token runs. */
const ITALIC_CODE_FONT = `italic ${CODE_FONT}`;

type ScrollHost = HTMLElement | typeof document.documentElement;

/** Locate the container that actually scrolls this element. */
function findScrollHost(el: HTMLElement): ScrollHost {
  let cur = el.parentElement;
  while (cur) {
    const oy = getComputedStyle(cur).overflowY;
    if (oy === "auto" || oy === "scroll") return cur;
    cur = cur.parentElement;
  }
  return document.documentElement;
}

// Registry so cross-card jumps (summaries rail "go to line", keyboard
// navigation) can scroll a canvas diff without depending on overlay rows
// being mounted.
type JumpMode = "center" | "nearest";
type CanvasJump = (line: number, mode: JumpMode) => void;
const jumps = new Map<string, Set<CanvasJump>>();

export function scrollToCanvasLine(filePath: string, line: number, mode: JumpMode = "center"): boolean {
  const set = jumps.get(filePath);
  if (!set || set.size === 0) return false;
  for (const fn of set) fn(line, mode);
  return true;
}

export interface CanvasDiffViewProps {
  filePath: string;
  /** Parsed diff the rows were built from — feeds the gpu-lexer file
   * versions (old/new text) for syntax highlighting. */
  sections: DiffSection[];
  rows: CanvasRow[];
  /** Comments by the line they render under (already side-resolved). */
  commentsByLine: Map<number, CommentDisplay[]>;
  findingsByLine: Map<number, ReviewFinding[]>;
  /** New-file numbers claimed by an added line; deletions only anchor
   * their blocks when no added line shares the number. */
  addNewNos: Set<number>;
  canComment: boolean;
  onCommentLine?: (kind: "add" | "del", line: number) => void;
  onResolve?: (id: string) => void;
  /** Single-comment "Send to agent" action, mirroring onResolve. */
  onSend?: (id: string) => void;
  /** Prebuilt composer panel + anchor, pinned under its row (always
   * mounted while open so the draft survives scrolling). */
  composer?: { kind: "add" | "del"; line: number; node: ReactNode } | null;
}

/** Wraps the canvas view in the gpu-lexer provider: both file versions parse
 * while the rows are already painting in plain mono. */
export const CanvasDiffView = memo(function CanvasDiffView(props: CanvasDiffViewProps) {
  return (
    <FileHighlightProvider path={props.filePath} sections={props.sections}>
      <CanvasDiffViewInner {...props} />
    </FileHighlightProvider>
  );
});

const CanvasDiffViewInner = memo(function CanvasDiffViewInner({
  filePath,
  rows,
  commentsByLine,
  findingsByLine,
  addNewNos,
  canComment,
  onCommentLine,
  onResolve,
  onSend,
  composer,
}: CanvasDiffViewProps) {
  const spacerRef = useRef<HTMLDivElement | null>(null);
  const paneRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const hitWrapRef = useRef<HTMLDivElement | null>(null);
  const hostRef = useRef<ScrollHost | null>(null);
  const [hostH, setHostH] = useState(0);
  const [fontTick, setFontTick] = useState(0);
  const [visible, setVisible] = useState<{ first: number; last: number }>({
    first: 0,
    last: 0,
  });
  // Card body width (QALAMIO-63): the canvas is container-fit, so metrics
  // derive from the spacer's clientWidth and re-derive on resize.
  const [containerW, setContainerW] = useState(0);
  const containerWRef = useRef(0);

  // Latest-model refs: scroll listeners stay bound while props move.
  const metricsRef = useRef<RowMetrics | null>(null);
  const flashRef = useRef<{ row: number; until: number } | null>(null);
  const visibleRef = useRef(visible);
  const rafRef = useRef(0);
  const firstPaintMarked = useRef(false);

  // Highlight + selection state for the painter: both resolve outside the
  // rAF callback (context/store subscriptions) and ride in via refs.
  const hi = useFileHighlight();
  const selection = useCanvasSelection();
  const hiRef = useRef(hi);
  hiRef.current = hi;
  const selRef = useRef<Selection>(selection);
  selRef.current = selection;

  // Token runs per row, computed lazily inside paint() and cached per
  // highlight state — a new state (spans resolved, model refreshed) starts a
  // fresh cache, so pending rows re-plan exactly once per resolution.
  const runsRef = useRef<WeakMap<CanvasRow, CodeRun[] | null> | null>(null);
  const rightRunsRef = useRef<WeakMap<CanvasRow, CodeRun[] | null> | null>(null);
  const runsCache = useMemo(() => new WeakMap<CanvasRow, CodeRun[] | null>(), [hi]);
  const rightRunsCache = useMemo(() => new WeakMap<CanvasRow, CodeRun[] | null>(), [hi]);

  /** Plan (or fetch cached) runs for one row — or its right split cell. */
  const runsFor = (
    row: CanvasRow,
    cell?: { kind: string; oldNo: number; newNo: number; text: string },
  ): CodeRun[] | null => {
    const cache = cell ? rightRunsRef.current : runsRef.current;
    if (!cache) return null;
    let runs = cache.get(row);
    if (runs === undefined) {
      runs = planRowRuns(row, hiRef.current, cell);
      cache.set(row, runs);
    }
    return runs;
  };

  /** Paint one code column: token runs when planned, plain mono otherwise,
   * truncated to the column budget — the 120-char ceiling (QALAMIO-64) or
   * the column edge, whichever is narrower — with a faint ⋯ continuation
   * marker after the last visible char. */
  const paintCode = (
    ctx: CanvasRenderingContext2D,
    row: CanvasRow,
    text: string,
    x: number,
    width: number,
    cw: number,
    y: number,
    cell?: { kind: string; oldNo: number; newNo: number; text: string },
  ) => {
    if (!text) return;
    // width arrives capped at MAX_CODE_COLS + 1 cells (m.codeBudget); the
    // -1 keeps the last cell free so the continuation marker never sits on
    // the column edge.
    const maxChars = Math.max(0, Math.floor(width / cw) - 1);
    const truncated = text.length > maxChars;
    const clipped = truncated ? text.slice(0, maxChars) : text;
    const runs = runsFor(row, cell);
    ctx.font = CODE_FONT;
    ctx.textAlign = "left";
    if (runs && runs.length > 0) {
      let font = CODE_FONT;
      for (const run of runs) {
        if (!run.text) continue;
        if (run.col >= clipped.length) continue;
        const runText = run.text.length > clipped.length - run.col ? run.text.slice(0, clipped.length - run.col) : run.text;
        const want = run.style?.italic ? ITALIC_CODE_FONT : CODE_FONT;
        if (want !== font) {
          ctx.font = want;
          font = want;
        }
        ctx.fillStyle = run.style?.color || COLORS.code;
        ctx.fillText(runText, x + run.col * cw, y + LINE_HEIGHT / 2 + 0.5);
      }
    } else {
      ctx.fillStyle = COLORS.code;
      ctx.fillText(clipped, x, y + LINE_HEIGHT / 2 + 0.5);
    }
    if (truncated) {
      ctx.font = CODE_FONT;
      ctx.textAlign = "left";
      ctx.fillStyle = COLORS.collapsedFaint;
      ctx.fillText("⋯", x + maxChars * cw, y + LINE_HEIGHT / 2 + 0.5);
    }
  };

  const metrics = useMemo(() => measureRows(rows, containerW), [rows, fontTick, containerW]);
  metricsRef.current = metrics;

  /** Re-read the spacer's width; a change re-derives metrics and repaints. */
  const remeasure = useCallback(() => {
    const spacer = spacerRef.current;
    if (!spacer) return;
    const w = spacer.clientWidth;
    if (w > 0 && w !== containerWRef.current) {
      containerWRef.current = w;
      setContainerW(w);
    }
  }, []);

  // Measure before the first browser paint so the first committed frame
  // already carries the real card width.
  useLayoutEffect(remeasure, [remeasure]);

  /** Row index → anchored overlay blocks (comments, findings). */
  const anchors = useMemo(() => {
    const byRow = new Map<number, { comments: CommentDisplay[]; findings: ReviewFinding[] }>();
    let composerRow = -1;
    for (let i = 0; i < rows.length; i++) {
      const r = rows[i];
      if (r.kind === "collapsed") continue;
      // Anchor line: new side where one exists; deletions anchor their old
      // number unless an added line claims it (split rows resolve the same
      // way — the right cell is the new side).
      const right = r.right;
      const line =
        right && right.kind === "add"
          ? right.newNo
          : right && right.kind === "ctx"
            ? right.newNo
            : r.kind === "add" || r.kind === "ctx"
              ? r.newNo
              : r.kind === "del" && !addNewNos.has(r.oldNo)
                ? r.oldNo
                : -1;
      const comments = line >= 0 ? commentsByLine.get(line) : undefined;
      const findings = line >= 0 ? findingsByLine.get(line) : undefined;
      if (comments?.length || findings?.length) {
        byRow.set(i, { comments: comments ?? [], findings: findings ?? [] });
      }
      const composerMatches =
        (composer &&
          ((composer.kind === "add" &&
            ((right && right.kind === "add" && right.newNo === composer.line) ||
              (!right && r.kind === "add" && r.newNo === composer.line))) ||
            (composer.kind === "del" && r.kind === "del" && r.oldNo === composer.line))) ||
        false;
      if (composerMatches) {
        composerRow = i;
      }
    }
    return { byRow, composerRow };
  }, [rows, commentsByLine, findingsByLine, addNewNos, composer]);

  const host = (): ScrollHost => {
    if (!hostRef.current) {
      hostRef.current = paneRef.current ? findScrollHost(paneRef.current) : document.documentElement;
    }
    return hostRef.current;
  };

  const paint = useCallback(() => {
    rafRef.current = 0;
    const canvas = canvasRef.current;
    const pane = paneRef.current;
    const spacer = spacerRef.current;
    const m = metricsRef.current;
    if (!canvas || !pane || !spacer || !m || m.rows.length === 0) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    const dpr = window.devicePixelRatio || 1;
    // The canvas fills the card body (container width, QALAMIO-63) — size
    // the backing from the canvas's own CSS box × dpr, or the bitmap
    // stretches and blurs.
    const w = canvas.clientWidth;
    const h = canvas.clientHeight;
    const bw = Math.round(w * dpr);
    const bh = Math.round(h * dpr);
    if (canvas.width !== bw || canvas.height !== bh) {
      canvas.width = bw;
      canvas.height = bh;
    }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);

    // Which rows does the card's intersection with the viewport cover?
    const sRect = spacer.getBoundingClientRect();
    const hRect = host().getBoundingClientRect();
    const paneOffset = Math.min(
      Math.max(hRect.top - sRect.top, 0),
      Math.max(0, m.totalHeight - h),
    );
    const total = m.rows.length;
    let first = Math.max(0, Math.floor(paneOffset / LINE_HEIGHT) - OVERSCAN_ROWS);
    let last = Math.min(total - 1, Math.ceil((paneOffset + h) / LINE_HEIGHT) + OVERSCAN_ROWS);

    // ---------- paint ----------
    ctx.fillStyle = COLORS.bg;
    ctx.fillRect(0, 0, w, h);
    ctx.textBaseline = "middle";

    const codeX = m.gutterWidth;
    const cw = charWidth();
    // Keyboard cursor + shift-selection: painted from the selection store so
    // every row inside the range keeps its tint, painted window or not.
    const selRange = selectionRangeFor(filePath, m.rows);
    for (let i = first; i <= last; i++) {
      const row = m.rows[i];
      const y = i * LINE_HEIGHT - paneOffset;
      if (row.kind === "collapsed") {
        ctx.fillStyle = COLORS.collapsedBg;
        ctx.fillRect(0, y, w, LINE_HEIGHT);
        ctx.fillStyle = COLORS.collapsedBorder;
        ctx.fillRect(0, y, w, 1);
        ctx.fillRect(0, y + LINE_HEIGHT - 1, w, 1);
        ctx.font = NUM_FONT;
        ctx.textAlign = "left";
        ctx.fillStyle = COLORS.collapsedFaint;
        ctx.fillText("›", 12, y + LINE_HEIGHT / 2 + 0.5);
        ctx.fillStyle = COLORS.collapsedText;
        ctx.fillText(`${row.count} unmodified lines`, 32, y + LINE_HEIGHT / 2 + 0.5);
        continue;
      }
      if (m.splitMid > 0 && row.right) {
        // Side-by-side: old column left of the divider, new column right
        // of it. The unified gutter (old numbers) serves the left column;
        // the same offsets repeat shifted right for the new column.
        const rightGutterX = m.splitMid;
        const rightCodeX = rightGutterX + m.gutterWidth;
        // column backgrounds + bars
        if (row.kind !== "ctx") {
          ctx.fillStyle = COLORS.delBg;
          ctx.fillRect(0, y, m.splitMid, LINE_HEIGHT);
          ctx.fillStyle = COLORS.delBar;
          ctx.fillRect(0, y, 2, LINE_HEIGHT);
        }
        if (row.right.kind !== "ctx" && row.right.kind !== "empty") {
          ctx.fillStyle = COLORS.addBg;
          ctx.fillRect(m.splitMid, y, w - m.splitMid, LINE_HEIGHT);
          ctx.fillStyle = COLORS.addBar;
          ctx.fillRect(m.splitMid, y, 2, LINE_HEIGHT);
        }
        // selection tints (full row, both columns)
        if (i === selRange.cursor) {
          ctx.fillStyle = COLORS.cursorTint;
          ctx.fillRect(0, y, w, LINE_HEIGHT);
        } else if (i >= selRange.lo && i <= selRange.hi) {
          ctx.fillStyle = COLORS.rangeTint;
          ctx.fillRect(0, y, w, LINE_HEIGHT);
        }
        // divider
        ctx.fillStyle = COLORS.collapsedBorder;
        ctx.fillRect(m.splitMid, y, 1, LINE_HEIGHT);
        // left gutter (old no) + marker
        ctx.font = NUM_FONT;
        ctx.textAlign = "right";
        ctx.fillStyle = COLORS.gutter;
        if (row.oldNo > 0) ctx.fillText(String(row.oldNo), m.oldNumRight, y + LINE_HEIGHT / 2 + 0.5);
        if (row.kind === "del") {
          ctx.textAlign = "left";
          ctx.fillStyle = COLORS.delMarker;
          ctx.fillText("−", m.markerX, y + LINE_HEIGHT / 2 + 0.5);
        }
        // right gutter (new no) + marker
        ctx.font = NUM_FONT;
        ctx.textAlign = "right";
        ctx.fillStyle = COLORS.gutter;
        if (row.right.newNo > 0) {
          ctx.fillText(String(row.right.newNo), rightGutterX + m.newNumRight, y + LINE_HEIGHT / 2 + 0.5);
        }
        if (row.right.kind === "add") {
          ctx.textAlign = "left";
          ctx.fillStyle = COLORS.addMarker;
          ctx.fillText("+", rightGutterX + m.markerX, y + LINE_HEIGHT / 2 + 0.5);
        }
        // left code (budget = column edge vs the 120-char cap, QALAMIO-64)
        paintCode(ctx, row, row.text, m.gutterWidth, Math.min(m.splitMid - m.gutterWidth, m.codeBudget), cw, y);
        // right code (empty filler cells paint nothing; same budget)
        if (row.right.kind !== "empty" && row.right.text) {
          const cell = { kind: row.right.kind, oldNo: row.oldNo, newNo: row.right.newNo, text: row.right.text };
          paintCode(ctx, row, row.right.text, rightCodeX, Math.min(m.contentWidth - rightCodeX, m.codeBudget), cw, y, cell);
        }
        continue;
      }
      if (row.kind !== "ctx") {
        const add = row.kind === "add";
        ctx.fillStyle = add ? COLORS.addBg : COLORS.delBg;
        ctx.fillRect(0, y, w, LINE_HEIGHT);
        ctx.fillStyle = add ? COLORS.addBar : COLORS.delBar;
        ctx.fillRect(0, y, 2, LINE_HEIGHT);
      }
      // selection tints (under the text, like the old row classes)
      if (i === selRange.cursor) {
        ctx.fillStyle = COLORS.cursorTint;
        ctx.fillRect(0, y, w, LINE_HEIGHT);
        ctx.fillStyle = COLORS.cursorBar;
        ctx.fillRect(0, y, 2, LINE_HEIGHT);
      } else if (i >= selRange.lo && i <= selRange.hi) {
        ctx.fillStyle = COLORS.rangeTint;
        ctx.fillRect(0, y, w, LINE_HEIGHT);
      }
      // gutter: old no, new no, +/-/space marker
      ctx.font = NUM_FONT;
      ctx.textAlign = "right";
      ctx.fillStyle = COLORS.gutter;
      if (row.oldNo > 0) ctx.fillText(String(row.oldNo), m.oldNumRight, y + LINE_HEIGHT / 2 + 0.5);
      if (row.newNo > 0) ctx.fillText(String(row.newNo), m.newNumRight, y + LINE_HEIGHT / 2 + 0.5);
      if (row.kind !== "ctx") {
        ctx.textAlign = "left";
        ctx.fillStyle = row.kind === "add" ? COLORS.addMarker : COLORS.delMarker;
        ctx.fillText(row.kind === "add" ? "+" : "−", m.markerX, y + LINE_HEIGHT / 2 + 0.5);
      }
      // code: token runs when highlighting is available, plain mono while
      // the gpu parse is in flight. paintCode truncates at the column
      // budget (QALAMIO-63 edge, QALAMIO-64 120-char cap) and drops token
      // runs past it — no horizontal scroll, no partial glyphs at the cut.
      if (row.text) {
        paintCode(ctx, row, row.text, codeX, m.codeBudget, cw, y);
      }
    }

    // keyboard-jump flash (summaries rail → line)
    const flash = flashRef.current;
    if (flash && flash.row >= first && flash.row <= last) {
      const y = flash.row * LINE_HEIGHT - paneOffset;
      ctx.fillStyle = COLORS.cursorTint;
      ctx.fillRect(0, y, w, LINE_HEIGHT);
      ctx.fillStyle = COLORS.cursorBar;
      ctx.fillRect(0, y, 2, LINE_HEIGHT);
    }

    // Hit rows ride the same offset the canvas just painted — written
    // imperatively so scrolling never re-renders React.
    const wrap = hitWrapRef.current;
    if (wrap) {
      wrap.style.transform = `translateY(${first * LINE_HEIGHT - paneOffset}px)`;
    }

    if (BIGDIFF_MODE) {
      // Perf harness: paint counter + first-paint measure (bigdiff mode).
      const dev = window as unknown as { __canvasPaints?: number };
      dev.__canvasPaints = (dev.__canvasPaints ?? 0) + 1;
      if (!firstPaintMarked.current) {
        firstPaintMarked.current = true;
        try {
          performance.mark("canvas:first-paint");
          if (performance.getEntriesByName("bigdiff:generated").length > 0) {
            performance.measure(
              "canvas:gen-to-first-paint",
              "bigdiff:generated",
              "canvas:first-paint",
            );
          }
        } catch {
          // marks unavailable — instrumentation only, never fatal
        }
      }
    }

    // Overlay window: only re-render when the painted window moved.
    const prev = visibleRef.current;
    if (prev.first !== first || prev.last !== last) {
      visibleRef.current = { first, last };
      setVisible({ first, last });
    }
  }, []);

  const schedulePaint = useCallback(() => {
    if (rafRef.current) return;
    rafRef.current = requestAnimationFrame(paint);
  }, [paint]);

  // Fresh token runs (spans resolved or failed) → repaint with the new plan.
  useEffect(() => {
    runsRef.current = runsCache;
    rightRunsRef.current = rightRunsCache;
    schedulePaint();
  }, [runsCache, rightRunsCache, schedulePaint]);

  // Selection changed elsewhere (keyboard nav, Esc) → repaint the tints.
  useEffect(() => {
    schedulePaint();
  }, [selection, schedulePaint]);

  const jumpToLine = useCallback(
    (line: number, mode: JumpMode = "center") => {
      const m = metricsRef.current;
      const spacer = spacerRef.current;
      if (!m || !spacer) return;
      // First row whose anchor line matches (added → new no, deleted → old;
      // split rows match either column).
      let row = -1;
      for (let i = 0; i < m.rows.length; i++) {
        const r = m.rows[i];
        if (
          (r.kind === "add" && r.newNo === line) ||
          (r.kind === "del" && r.oldNo === line) ||
          (r.kind === "ctx" && (r.newNo === line || r.oldNo === line)) ||
          (r.right != null &&
            ((r.right.kind === "add" && r.right.newNo === line) ||
              (r.right.kind === "ctx" && r.right.newNo === line) ||
              (r.kind === "del" && r.oldNo === line)))
        ) {
          row = i;
          break;
        }
      }
      if (row < 0) return;
      const h = host();
      const sRect = spacer.getBoundingClientRect();
      const hRect = h.getBoundingClientRect();
      if (mode === "nearest") {
        // Keyboard nav: scroll only when the row is out of view, and just
        // far enough — per-keystroke centering would feel like the page is
        // bouncing.
        const top = sRect.top + row * LINE_HEIGHT;
        const viewTop = hRect.top;
        const viewBottom = viewTop + h.clientHeight;
        if (top < viewTop) h.scrollTop += top - viewTop;
        else if (top + LINE_HEIGHT > viewBottom) h.scrollTop += top + LINE_HEIGHT - viewBottom;
      } else {
        const target = sRect.top + row * LINE_HEIGHT - (hRect.top + h.clientHeight / 2);
        h.scrollTop += target;
      }
      flashRef.current = { row, until: Date.now() + 1500 };
      schedulePaint();
      window.setTimeout(() => {
        flashRef.current = null;
        schedulePaint();
      }, 1500);
    },
    [schedulePaint],
  );

  // Publish the row model to the keyboard-navigation registry (selection
  // store) for as long as this card is mounted.
  useEffect(() => registerCanvasRows(filePath, rows), [filePath, rows]);

  // Model swaps (live diff refresh) resize the canvas without a pane resize.
  useEffect(() => {
    schedulePaint();
  }, [metrics, schedulePaint]);

  // Wire listeners once; refs keep the handlers current.
  useEffect(() => {
    const pane = paneRef.current;
    const spacer = spacerRef.current;
    if (!pane || !spacer) return;
    const h = host();
    hostRef.current = h;
    h.addEventListener("scroll", schedulePaint, { passive: true });
    const ro = new ResizeObserver(() => {
      setHostH(h.clientHeight);
      remeasure();
      schedulePaint();
    });
    // The spacer carries the card body width (QALAMIO-63); the pane and the
    // scroll host track card mount/height changes.
    ro.observe(spacer);
    ro.observe(pane);
    ro.observe(h);
    const onResize = () => {
      remeasure();
      schedulePaint();
    };
    window.addEventListener("resize", onResize);
    // Remeasure when web fonts finish loading (metrics may predate the font).
    let cancelled = false;
    document.fonts?.ready.then(() => {
      if (!cancelled) {
        invalidateCharWidth();
        setFontTick((t) => t + 1);
      }
    });
    schedulePaint();
    return () => {
      cancelled = true;
      h.removeEventListener("scroll", schedulePaint);
      ro.disconnect();
      window.removeEventListener("resize", onResize);
      if (rafRef.current) cancelAnimationFrame(rafRef.current);
      rafRef.current = 0;
    };
  }, [schedulePaint, remeasure]);

  // Cross-card jump registry.
  useEffect(() => {
    let set = jumps.get(filePath);
    if (!set) {
      set = new Set();
      jumps.set(filePath, set);
    }
    set.add(jumpToLine);
    return () => {
      set!.delete(jumpToLine);
      if (set!.size === 0) jumps.delete(filePath);
    };
  }, [filePath, jumpToLine]);

  if (rows.length === 0) return null;

  const paneH = Math.min(metrics.totalHeight, hostH || metrics.totalHeight);
  const { first, last } = visible;

  // Hit rows for the visible window (+ data-kbd-* for keyboard flows).
  const hitRows: ReactNode[] = [];
  const split = metrics.splitMid > 0;
  for (let i = first; i <= last && i < rows.length; i++) {
    const row = rows[i];
    if (row.kind === "collapsed") continue;
    if (split && row.right) {
      // Split mode: two click zones — old side comments on the deleted
      // line, new side on the added line (anchors stay new-side overall).
      const leftClickable = canComment && onCommentLine && row.kind === "del";
      const rightClickable =
        canComment && onCommentLine && (row.right.kind === "add" || row.right.kind === "ctx");
      hitRows.push(
        <div key={i} className="absolute left-0 right-0" style={{ top: (i - first) * LINE_HEIGHT, height: LINE_HEIGHT }}>
          <div
            data-kbd-file={filePath}
            data-kbd-kind={row.kind}
            data-kbd-line={row.oldNo}
            title={leftClickable ? "Click to comment on this line" : undefined}
            className="absolute top-0 bottom-0 left-0"
            style={{ width: metrics.splitMid, cursor: leftClickable ? "pointer" : undefined }}
            onClick={leftClickable ? () => onCommentLine!("del", row.oldNo) : undefined}
          />
          <div
            title={rightClickable ? "Click to comment on this line" : undefined}
            className="absolute top-0 bottom-0 right-0"
            style={{
              left: metrics.splitMid,
              width: metrics.contentWidth - metrics.splitMid,
              cursor: rightClickable ? "pointer" : undefined,
            }}
            onClick={
              rightClickable && row.right.kind !== "empty" && row.right.newNo > 0
                ? () => onCommentLine!("add", row.right!.newNo)
                : undefined
            }
          />
        </div>,
      );
      continue;
    }
    const clickable = canComment && onCommentLine && row.kind !== "ctx";
    hitRows.push(
      <div
        key={i}
        data-kbd-file={filePath}
        data-kbd-kind={row.kind}
        data-kbd-line={row.kind === "del" ? row.oldNo : row.newNo}
        title={clickable ? "Click to comment on this line" : undefined}
        className="absolute left-0 right-0"
        style={{ top: (i - first) * LINE_HEIGHT, height: LINE_HEIGHT, cursor: clickable ? "pointer" : undefined }}
        onClick={
          clickable
            ? () =>
                onCommentLine!(
                  row.kind as "add" | "del",
                  row.kind === "add" ? row.newNo : row.oldNo,
                )
            : undefined
        }
      >
        {/* hit rows carry data-kbd-* for click flows; tints paint on the
            canvas from the selection store */}
      </div>,
    );
  }

  // Anchored blocks near the window (composer always, draft safety).
  const blocks: ReactNode[] = [];
  const blockLo = Math.max(0, first - BLOCK_LOOKBACK);
  const blockHi = Math.min(rows.length - 1, last + 1);
  for (const [rowIdx, b] of anchors.byRow) {
    if (rowIdx < blockLo || rowIdx > blockHi) continue;
    blocks.push(
      <div key={rowIdx} className="absolute inset-x-0 z-10" style={{ top: (rowIdx + 1) * LINE_HEIGHT }}>
        {b.comments.map((c) => (
          <CommentBlock key={c.id} comment={c} onResolve={onResolve} onSend={onSend} />
        ))}
        {b.findings.map((f) => (
          <FindingBlock key={f.id} finding={f} />
        ))}
      </div>,
    );
  }

  return (
    <div ref={spacerRef} className="relative" style={{ height: metrics.totalHeight }}>
      <div
        ref={paneRef}
        className="sticky top-0 overflow-hidden"
        style={{ height: paneH }}
      >
        <canvas
          ref={canvasRef}
          className="block"
          style={{ width: "100%", height: "100%" }}
        />
        {/* Hit layer: transparent rows over the painted window. paint() owns
            the wrapper transform imperatively — React must not — so clicks
            stay glued to the canvas rows without re-rendering on every
            scroll frame. */}
        {hitRows.length > 0 && (
          <div
            ref={hitWrapRef}
            className="absolute left-0"
            style={{
              top: 0,
              width: metrics.contentWidth,
              height: (last - first + 1) * LINE_HEIGHT,
            }}
          >
            {hitRows}
          </div>
        )}
      </div>
      {/* anchored comment/finding/composer panels — DOM, native scroll */}
      {blocks}
      {anchors.composerRow >= 0 && composer ? (
        <div className="absolute inset-x-0 z-10" style={{ top: (anchors.composerRow + 1) * LINE_HEIGHT }}>
          {composer.node}
        </div>
      ) : null}
    </div>
  );
});
