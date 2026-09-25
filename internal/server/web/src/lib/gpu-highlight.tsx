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

// ---------- parser loader (lazy, single-flight, fail-closed to fallback) ----------

type ParseFn = (code: string) => Promise<GpuSpan[]>;

let parserPromise: Promise<ParseFn | null> | null = null;
let gpuBroken = false;

/** Whether the WebGPU lexer gave up for this session (no device, or a parse
 * threw). Never unsets — every key falls back to the regex tokenizer. */
export function isGpuBroken(): boolean {
  return gpuBroken;
}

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

/** Sentinel cached for a key whose parse failed or never started because the
 * lexer is dead — lets subscribers tell "in flight" (null) from "settled
 * fallback" without polling. */
const FAILED = Symbol("gpu-highlight:failed");

type SpanSnap = GpuSpan[] | null | typeof FAILED;

const spansCache = new Map<string, SpanSnap>();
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
      } else {
        // No usable spans: settle the key on the failure sentinel so
        // subscribers switch to their fallback instead of waiting forever.
        spansCache.set(key, FAILED);
      }
      pruneCache();
      // Notify on failure too so subscribers re-check and settle.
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

/** Span snapshot for a file-version text; kicks off the parse and re-renders
 * when it settles: null = still parsing, FAILED = lexer dead for this key. */
export function useGpuSpans(key: string, text: string): SpanSnap {
  const getSnapshot = useCallback(() => spansCache.get(key) ?? null, [key]);
  const subscribe = useCallback((cb: () => void) => subscribeKey(key, text, cb), [key, text]);
  return useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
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
  /** True when this side will never produce spans (lexer dead or nothing to
   * parse) — consumers paint their regex fallback instead of waiting. */
  failed: boolean;
}

export interface FileHighlightState {
  old: SideState;
  new: SideState;
}

const FileHighlightContext = createContext<FileHighlightState | null>(null);

/** Settles one span snapshot into SideState fields. A null snapshot with a
 * dead lexer means the key was never requested — settled fallback too. */
function sideState(v: FileVersion, snap: SpanSnap): SideState {
  if (Array.isArray(snap)) return { ...v, spans: snap, failed: false };
  return {
    ...v,
    spans: null,
    failed: snap === FAILED || isGpuBroken() || v.text.length === 0,
  };
}

/**
 * Rebuilds both file versions from the diff sections, parses them with
 * gpu-lexer, and exposes per-line spans to painters below. Renders children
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
  const oldSnap = useGpuSpans(oldKey, oldV.text);
  const newSnap = useGpuSpans(newKey, newV.text);
  const value = useMemo<FileHighlightState>(
    () => ({
      old: sideState(oldV, oldSnap),
      new: sideState(newV, newSnap),
    }),
    [oldV, newV, oldSnap, newSnap],
  );
  return <FileHighlightContext.Provider value={value}>{children}</FileHighlightContext.Provider>;
}

/** Both-sides highlight state for the enclosing FileHighlightProvider, or
 * null outside one. Painters combine spans with their own fallback. */
export function useFileHighlight(): FileHighlightState | null {
  return useContext(FileHighlightContext);
}
