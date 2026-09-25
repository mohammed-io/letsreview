import {
  createContext,
  useCallback,
  useContext,
  useMemo,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import type { DiffSection } from "../types";

// ---------- gpu-lexer integration ----------
//
// Syntax highlighting powered by gpu-lexer (https://gpu-lexer.vercel.app) — a
// tiny language-agnostic WebGPU model that runs entirely in the browser. No
// code ever leaves the machine; the model weights ship inside the bundle.
//
// Design:
//   - One `parse()` call per file version (old/new text rebuilt from the diff
//     rows) so the model sees whole-file context instead of isolated lines.
//   - Spans are sliced back per diff line and verified against the row text —
//     any mismatch silently falls back to the regex highlighter.
//   - Until spans arrive (or when WebGPU is missing) callers render their own
//     sync fallback, so the diff is never blank or blocked on the GPU.

export type SpanType =
  | "plain"
  | "comment"
  | "string"
  | "number"
  | "keyword"
  | "type"
  | "function"
  | "constant"
  | "operator";

export interface GpuSpan {
  type: SpanType;
  start: number;
  end: number;
}

// GitHub-dark palette, consistent with the regex fallback highlighters.
const SPAN_CLS: Record<SpanType, string> = {
  plain: "",
  comment: "italic text-[#8b949e]",
  string: "text-[#a5d6ff]",
  number: "text-[#79c0ff]",
  keyword: "text-[#ff7b72]",
  type: "text-[#ffa657]",
  function: "text-[#d2a8ff]",
  constant: "text-[#79c0ff]",
  operator: "",
};

// ---------- parser loader (lazy, single-flight, fail-closed to fallback) ----------

type ParseFn = (code: string) => Promise<GpuSpan[]>;

let parserPromise: Promise<ParseFn | null> | null = null;
let gpuBroken = false;

function loadParser(): Promise<ParseFn | null> {
  parserPromise ??= (async () => {
    try {
      if (typeof navigator === "undefined" || !("gpu" in navigator) || !navigator.gpu) {
        return null;
      }
      const mod = await import("gpu-lexer");
      return mod.parse;
    } catch {
      return null;
    }
  })();
  return parserPromise;
}

// ---------- span store: cache + subscriptions ----------

const spansCache = new Map<string, GpuSpan[]>();
const pending = new Map<string, Promise<void>>();
const listeners = new Map<string, Set<() => void>>();

const CACHE_MAX = 256;

function pruneCache() {
  if (spansCache.size <= CACHE_MAX) return;
  for (const key of spansCache.keys()) {
    if (spansCache.size <= CACHE_MAX) break;
    if (!listeners.get(key)?.size) spansCache.delete(key);
  }
  if (spansCache.size > CACHE_MAX) spansCache.clear();
}

function notify(key: string) {
  for (const fn of listeners.get(key) ?? []) fn();
}

// Parses are serialized: the WebGPU device warms up once and concurrent
// submissions buy nothing for a page of file cards.
let chain: Promise<unknown> = Promise.resolve();

function requestSpans(key: string, text: string): void {
  if (gpuBroken || text.length === 0 || spansCache.has(key) || pending.has(key)) return;
  const task = chain
    .then(async () => {
      const parse = await loadParser();
      if (!parse) {
        gpuBroken = true;
        return null;
      }
      try {
        return await parse(text);
      } catch {
        gpuBroken = true;
        return null;
      }
    })
    .then((spans: GpuSpan[] | null) => {
      pending.delete(key);
      if (spans && spans.length > 0) {
        spans.sort((a, b) => a.start - b.start);
        spansCache.set(key, spans);
        pruneCache();
      }
      // Notify even on failure so subscribers re-check and settle on fallback.
      notify(key);
    });
  pending.set(key, task);
  chain = task.catch(() => {});
}

function subscribeKey(key: string, text: string, onChange: () => void): () => void {
  requestSpans(key, text);
  let set = listeners.get(key);
  if (!set) listeners.set(key, (set = new Set()));
  set.add(onChange);
  return () => {
    set.delete(onChange);
    if (set.size === 0) listeners.delete(key);
  };
}

/** Spans for a file-version text; kicks off the parse and re-renders when ready. */
export function useGpuSpans(key: string, text: string): GpuSpan[] | null {
  const getSnapshot = useCallback(() => spansCache.get(key) ?? null, [key]);
  const subscribe = useCallback((cb: () => void) => subscribeKey(key, text, cb), [key, text]);
  return useSyncExternalStore(subscribe, getSnapshot);
}

// ---------- file-version reconstruction from diff rows ----------

export interface FileVersion {
  /** Visible lines of this side, joined with newlines. */
  text: string;
  /** Line number -> [start, end) offset into `text` (first occurrence wins). */
  offsets: Map<number, [number, number]>;
}

export function buildFileVersion(sections: DiffSection[], side: "old" | "new"): FileVersion {
  const parts: string[] = [];
  const offsets = new Map<number, [number, number]>();
  let pos = 0;
  const add = (no: number, code: string) => {
    if (offsets.has(no)) return;
    if (parts.length > 0) {
      parts.push("\n");
      pos += 1;
    }
    parts.push(code);
    offsets.set(no, [pos, pos + code.length]);
    pos += code.length;
  };
  for (const sec of sections) {
    if (sec.type !== "rows") continue;
    for (const row of sec.rows) {
      if (side === "old") {
        if (row.type === "ctx") add(row.oldNo, row.oldCode);
        else if (row.type === "del") add(row.oldNo, row.oldCode);
      } else {
        if (row.type === "ctx") add(row.newNo, row.newCode);
        else if (row.type === "add") add(row.newNo, row.newCode);
        else if (row.delNewCode != null && row.delNewNo != null) add(row.delNewNo, row.delNewCode);
      }
    }
  }
  return { text: parts.join(""), offsets };
}

/** Cheap content fingerprint so a changed file re-parses on the next poll. */
function hashText(s: string): string {
  let h = 5381;
  for (let i = 0; i < s.length; i++) h = (((h << 5) + h) | 0) ^ s.charCodeAt(i);
  return `${(h >>> 0).toString(36)}:${s.length}`;
}

// ---------- per-file React wiring ----------

export interface SideState extends FileVersion {
  spans: GpuSpan[] | null;
}

export type SideName = "old" | "new";

export interface FileHighlightState {
  old: SideState;
  new: SideState;
}

const FileHighlightContext = createContext<FileHighlightState | null>(null);

/**
 * Rebuilds both file versions from the diff sections, parses them with
 * gpu-lexer, and exposes per-line spans to code cells below. Renders children
 * immediately — spans arrive asynchronously and trigger one re-render.
 */
export function FileHighlightProvider({
  path,
  sections,
  children,
}: {
  path: string;
  sections: DiffSection[];
  children: ReactNode;
}) {
  const oldV = useMemo(() => buildFileVersion(sections, "old"), [sections]);
  const newV = useMemo(() => buildFileVersion(sections, "new"), [sections]);
  const oldKey = `${path}\u0000old\u0000${hashText(oldV.text)}`;
  const newKey = `${path}\u0000new\u0000${hashText(newV.text)}`;
  const oldSpans = useGpuSpans(oldKey, oldV.text);
  const newSpans = useGpuSpans(newKey, newV.text);
  const value = useMemo<FileHighlightState>(
    () => ({
      old: { ...oldV, spans: oldSpans },
      new: { ...newV, spans: newSpans },
    }),
    [oldV, newV, oldSpans, newSpans],
  );
  return <FileHighlightContext.Provider value={value}>{children}</FileHighlightContext.Provider>;
}

// ---------- per-line rendering ----------

/**
 * Renders one diff line from whole-file GPU spans, or null when spans are not
 * (yet) available or the line is not part of the reconstructed text. The
 * slice is verified against `code` so a stale cache can never mislabel text.
 */
export function gpuLineNode(side: SideState | undefined, no: number | undefined, code: string): ReactNode | null {
  if (!side || !side.spans || no == null) return null;
  const range = side.offsets.get(no);
  if (!range) return null;
  const [start, end] = range;
  if (side.text.slice(start, end) !== code) return null;

  const out: ReactNode[] = [];
  let cursor = start;
  let k = 0;
  for (const span of side.spans) {
    if (span.end <= start) continue;
    if (span.start >= end) break;
    const s0 = Math.max(span.start, start);
    const s1 = Math.min(span.end, end);
    if (s0 > cursor) out.push(side.text.slice(cursor, s0));
    const cls = SPAN_CLS[span.type];
    const txt = side.text.slice(s0, s1);
    out.push(cls ? <span key={k++} className={cls}>{txt}</span> : txt);
    cursor = s1;
  }
  if (cursor < end) out.push(side.text.slice(cursor, end));
  return out;
}

/** Context lookup for a diff line; consumers combine with their own fallback. */
export function useGpuLine(
  sideName: SideName | undefined,
  no: number | undefined,
  code: string,
): ReactNode | null {
  const state = useContext(FileHighlightContext);
  return sideName ? gpuLineNode(state?.[sideName], no, code) : null;
}
