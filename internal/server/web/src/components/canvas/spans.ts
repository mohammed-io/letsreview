import type { FileHighlightState, GpuSpan, SpanType } from "../../lib/gpu-highlight";
import { isGpuBroken } from "../../lib/gpu-highlight";
import { tokenize, type TokKind } from "../../pages/files/highlight";
import { expandTabs, type CanvasRow } from "./rows";

// ---------- canvas syntax highlighting plan ----------
//
// Token colors: the exact palette the DOM highlighter painted (gpu-lexer's
// SPAN_CLS + the regex fallback's KIND_CLASS), kept as paint-time constants —
// a <canvas> cannot wear Tailwind classes. Comment spans keep the DOM
// renderer's italic style.
//
// Per row the plan is either:
//   - CodeRun[]     — token runs in expanded-text columns (paint them), or
//   - null          — the gpu-lexer parse is still in flight; paint plain
//                     mono now and swap the runs in when it resolves.

export interface RunStyle {
  color: string;
  italic: boolean;
}

export interface CodeRun {
  /** Column in the tab-expanded row text where the run starts. */
  col: number;
  text: string;
  /** null paints the base code color. */
  style: RunStyle | null;
}

const ITALIC_COMMENT: RunStyle = { color: "#8b949e", italic: true };

const GPU_STYLE: Record<SpanType, RunStyle | null> = {
  plain: null,
  comment: ITALIC_COMMENT,
  string: { color: "#a5d6ff", italic: false },
  number: { color: "#79c0ff", italic: false },
  keyword: { color: "#ff7b72", italic: false },
  type: { color: "#ffa657", italic: false },
  function: { color: "#d2a8ff", italic: false },
  constant: { color: "#79c0ff", italic: false },
  operator: null,
};

const REGEX_STYLE: Record<TokKind, RunStyle | null> = {
  plain: null,
  comment: { color: "#8b949e", italic: false },
  string: { color: "#a5d6ff", italic: false },
  keyword: { color: "#ff7b72", italic: false },
};

/** Whole-row regex fallback for when WebGPU is unavailable or a span slice
 * failed verification. Tokens cover the expanded text end to end. */
function regexRuns(text: string): CodeRun[] {
  const runs: CodeRun[] = [];
  let col = 0;
  for (const t of tokenize(text)) {
    runs.push({ col, text: t.text, style: REGEX_STYLE[t.kind] });
    col += t.text.length;
  }
  return runs;
}

/** Slice whole-file GPU spans down to one row and translate raw-text offsets
 * into expanded-text columns. [start, end) is the row's range in file text
 * coordinates; the caller has already verified that expandTabs(raw) === row
 * text. Plain/operator spans are skipped — the painter fills uncovered
 * columns with the base color. */
function gpuRuns(spans: GpuSpan[], start: number, end: number, raw: string): CodeRun[] {
  // Raw index (row-local) -> expanded column map (a tab widens to the next
  // 8-col stop, every other character is one cell; entries cover
  // raw.length + 1 so a span ending exactly at EOL maps to the row's end).
  const map = new Int32Array(raw.length + 1);
  let col = 0;
  for (let i = 0; i < raw.length; i++) {
    map[i] = col;
    col += raw[i] === "\t" ? 8 - (col % 8) : 1;
  }
  map[raw.length] = col;

  const runs: CodeRun[] = [];
  let cursor = 0; // expanded column of the first unpainted character
  for (const span of spans) {
    if (span.end <= start) continue;
    if (span.start >= end) break;
    const s0 = Math.max(span.start, start) - start;
    const s1 = Math.min(span.end, end) - start;
    if (s1 <= s0) continue;
    const style = GPU_STYLE[span.type];
    if (!style) continue;
    if (s0 > cursor) runs.push({ col: map[cursor], text: raw.slice(cursor, s0), style: null });
    runs.push({ col: map[s0], text: raw.slice(s0, s1), style });
    cursor = s1;
  }
  if (cursor < raw.length) {
    runs.push({ col: map[cursor], text: raw.slice(cursor), style: null });
  }
  return runs;
}

/**
 * Paint plan for one row. Highlight source follows the DOM renderer: added
 * rows from new-file text, deleted rows from old-file text, context rows
 * from old (identical to new).
 */
export function planRowRuns(
  row: CanvasRow,
  hi: FileHighlightState | null,
  cell?: { kind: string; oldNo: number; newNo: number; text: string },
): CodeRun[] | null {
  const kind = cell ? cell.kind : row.kind;
  const text = cell ? cell.text : row.text;
  const side = kind === "add" ? hi?.new : hi?.old;
  const no = kind === "add" ? cell ? cell.newNo : row.newNo : cell ? cell.oldNo : row.oldNo;
  if (!side || no <= 0) return regexRuns(text);
  const range = side.offsets.get(no);
  if (!range) return regexRuns(text);
  const raw = side.text.slice(range[0], range[1]);
  if (side.spans) {
    // Verified slice: raw text must expand to exactly the row text.
    if (expandTabs(raw) !== text) return regexRuns(text);
    return gpuRuns(side.spans, range[0], range[1], raw);
  }
  // Parse still in flight → paint plain mono and swap in when it resolves;
  // lexer dead (or nothing parsed) → regex tokenizer fallback.
  if (side.failed || raw.length === 0) return regexRuns(text);
  return null;
}
