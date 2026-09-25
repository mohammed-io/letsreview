import { useSyncExternalStore } from "react";
import type { CanvasRow } from "./rows";

// ---------- keyboard cursor + selection state for canvas diffs ----------
//
// The canvases paint rows only inside the visible window, so the keyboard
// cursor and the shift-selection cannot live in DOM classes — unmounted rows
// would silently drop their tint. Both live HERE, in row-model state, and
// every card's canvas paints the tints for its own rows wherever they fall
// inside the selected range.
//
// The files view registers the display order of its cards; cards register
// their flat row model when mounted (like the jump registry). The keyboard
// handler in FilesPage walks this registry — j/k cross file boundaries in
// display order and skip collapsed bars, which carry no line numbers.

/** Where the keyboard cursor sits: a row of one card, addressed by the same
 * identity as the DOM overlay's data-kbd-* attributes. */
export interface CursorPos {
  file: string;
  kind: "ctx" | "add" | "del";
  /** old-file number for del rows, new-file number otherwise. */
  line: number;
}

export interface Selection {
  cursor: CursorPos | null;
  /** Shift-selection anchor; null when no range is selected. */
  anchor: CursorPos | null;
}

// -- registered card row models (mounted cards only) --

const cards = new Map<string, CanvasRow[]>();
let fileOrder: string[] = [];

/** A mounted card publishes its row model; the unregister fn runs on unmount. */
export function registerCanvasRows(filePath: string, rows: CanvasRow[]): () => void {
  cards.set(filePath, rows);
  return () => {
    if (cards.get(filePath) === rows) cards.delete(filePath);
  };
}

/** Display order (top to bottom) of the file cards in the diff view. */
export function setCanvasFileOrder(paths: string[]): void {
  fileOrder = paths;
}

/** Registered files in display order — unmounted cards are skipped. */
function orderedFiles(): string[] {
  const out: string[] = [];
  for (const f of fileOrder) if (cards.has(f)) out.push(f);
  return out;
}

/** Row index for a cursor position within its card, or -1 when the model has
 * been refreshed (poll) or the card unmounted. */
export function rowIndexOf(file: string, pos: CursorPos): number {
  const rows = cards.get(file);
  if (!rows) return -1;
  for (let i = 0; i < rows.length; i++) {
    const r = rows[i];
    // Same identity as the overlay's data-kbd-line: old number for del rows.
    if (r.kind === pos.kind && (r.kind === "del" ? r.oldNo : r.newNo) === pos.line) return i;
  }
  return -1;
}

/** Row model entry for a cursor position, or null when gone. */
export function rowAt(pos: CursorPos): CanvasRow | null {
  const rows = cards.get(pos.file);
  const i = rows ? rowIndexOf(pos.file, pos) : -1;
  return rows && i >= 0 ? rows[i] : null;
}

function toPos(file: string, r: CanvasRow): CursorPos {
  // Collapsed bars never reach here — firstNavigable/step skip them.
  return { file, kind: r.kind as CursorPos["kind"], line: r.kind === "del" ? r.oldNo : r.newNo };
}

function firstNavigable(rows: CanvasRow[], dir: 1 | -1): number {
  if (dir === 1) {
    for (let i = 0; i < rows.length; i++) if (rows[i].kind !== "collapsed") return i;
  } else {
    for (let i = rows.length - 1; i >= 0; i--) if (rows[i].kind !== "collapsed") return i;
  }
  return -1;
}

/**
 * Move one row from `pos`, skipping collapsed bars and crossing file
 * boundaries in display order; returns null at the ends (clamped stay) or
 * when nothing is navigable. A stale position (model refreshed, card
 * culled) re-homes to the nearest end.
 */
export function step(pos: CursorPos | null, dir: 1 | -1): CursorPos | null {
  const files = orderedFiles();
  if (files.length === 0) return null;
  if (!pos || rowIndexOf(pos.file, pos) < 0) {
    const f = dir === 1 ? files[0] : files[files.length - 1];
    const rows = cards.get(f)!;
    const i = firstNavigable(rows, dir);
    return i < 0 ? null : toPos(f, rows[i]);
  }
  let fi = files.indexOf(pos.file);
  if (fi < 0) fi = 0;
  const rows = cards.get(files[fi])!;
  for (let i = rowIndexOf(pos.file, pos) + dir; i >= 0 && i < rows.length; i += dir) {
    if (rows[i].kind !== "collapsed") return toPos(files[fi], rows[i]);
  }
  for (let f = fi + dir; f >= 0 && f < files.length; f += dir) {
    const fr = cards.get(files[f])!;
    const j = firstNavigable(fr, dir);
    if (j >= 0) return toPos(files[f], fr[j]);
  }
  return null;
}

// -- selection store --

let sel: Selection = { cursor: null, anchor: null };
const selListeners = new Set<() => void>();

export function getSelection(): Selection {
  return sel;
}

export function setSelection(cursor: CursorPos | null, anchor: CursorPos | null): void {
  sel = { cursor, anchor };
  for (const l of selListeners) l();
}

/** Esc semantics: drop the range, keep the cursor. */
export function clearSelection(): void {
  if (!sel.anchor) return;
  setSelection(sel.cursor, null);
}

export function useCanvasSelection(): Selection {
  return useSyncExternalStore(
    (cb) => {
      selListeners.add(cb);
      return () => selListeners.delete(cb);
    },
    () => sel,
    () => sel,
  );
}

// -- tint resolution (paint-side) --

export interface SelectionRange {
  /** Row index of the cursor in this card's model (-1 when elsewhere). */
  cursor: number;
  /** Inclusive tint range; empty when the selection does not touch this card. */
  lo: number;
  hi: number;
}

/**
 * Which rows of one card sit inside the current selection. Same-file
 * selections map to their row indices; ranges that span files tint every
 * row of the cards between anchor and cursor in display order.
 */
export function selectionRangeFor(filePath: string, rows: CanvasRow[]): SelectionRange {
  const sel = getSelection();
  const res: SelectionRange = { cursor: -1, lo: -1, hi: -1 };
  if (!sel.cursor) return res;
  res.cursor = rowIndexOf(filePath, sel.cursor);
  if (!sel.anchor) return res;
  const aFile = sel.anchor.file;
  const cFile = sel.cursor.file;
  if (aFile === cFile) {
    if (aFile !== filePath) return res;
    const ai = rowIndexOf(filePath, sel.anchor);
    if (ai < 0 || res.cursor < 0) return res;
    res.lo = Math.min(ai, res.cursor);
    res.hi = Math.max(ai, res.cursor);
    return res;
  }
  // Range spans files: everything between the two endpoints in display order.
  const files = orderedFiles();
  const ai = files.indexOf(aFile);
  const ci = files.indexOf(cFile);
  const me = files.indexOf(filePath);
  if (ai < 0 || ci < 0 || me < 0) return res;
  const lo = Math.min(ai, ci);
  const hi = Math.max(ai, ci);
  if (me < lo || me > hi) return res;
  res.lo = 0;
  res.hi = rows.length - 1;
  return res;
}
