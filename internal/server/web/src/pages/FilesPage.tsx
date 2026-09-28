import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useStack } from "../lib/api";
import { allChangedFiles, useStackFiles } from "../lib/layer-api";
import { useRoute } from "../router";
import { openComposer } from "../lib/feedback";
import { setFileCollapsed } from "../store";
import { bigDiffFiles } from "../components/canvas/bigdiff";
import { scrollToCanvasLine } from "../components/canvas/DiffCanvas";
import {
  clearSelection,
  getSelection,
  rowAt,
  rowIndexOf,
  setCanvasFileOrder,
  setSelection,
  step,
} from "../components/canvas/selection";
import { FileCard } from "./layer/DiffViewer";
import { DiffViewToggle } from "../components/DiffViewToggle";
import SummariesRail from "./layer/SummariesRail";

/**
 * Renders children only when the wrapper nears the viewport, culling far
 * cards to a fixed-height placeholder so a 350-file diff never mounts tens of
 * thousands of diff rows at once. The placeholder keeps the scrollbar honest
 * while the card is away; internal card state resets on cull (like GitHub).
 */
function LazyMount({ children, estimate }: { children: ReactNode; estimate: number }) {
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const innerRef = useRef<HTMLDivElement | null>(null);
  const [near, setNear] = useState(false);
  const [height, setHeight] = useState(estimate);

  useEffect(() => {
    const el = wrapRef.current;
    if (!el) return;
    const io = new IntersectionObserver(
      (entries) => {
        for (const e of entries) {
          if (e.isIntersecting) {
            setNear(true);
          } else {
            setHeight(innerRef.current ? innerRef.current.offsetHeight : estimate);
            setNear(false);
          }
        }
      },
      { rootMargin: "1200px 0px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [estimate]);

  return (
    <div ref={wrapRef} style={near ? undefined : { height }}>
      {near ? <div ref={innerRef}>{children}</div> : null}
    </div>
  );
}

// The files view is one continuous, virtualized scroll of every changed file
// (all lines, like GitHub's Files-changed tab) — no per-file navigation.
// Clicking a diff line comments on it; the sidebar's Files tab jumps between
// files.
export default function FilesPage({ file: fileProp }: { file?: string } = {}) {
  const route = useRoute();
  const target = fileProp ?? (route.name === "files" ? route.file : undefined);

  const stackEntry = useStack();
  const layers = stackEntry.status === "ready" ? stackEntry.stack.layers : [];
  // Full diffs, bulk-loaded once — never per file. Until it lands, cards
  // render from the overview metadata (headers immediately, diffs fill in).
  const bulkEntry = useStackFiles(true);
  // Dev fixture: ?bigdiff in the hash replaces the server file list with a
  // synthetic 50k-row diff so canvas scroll/perf is testable standalone.
  const synthetic = useMemo(() => bigDiffFiles(), []);
  const files = useMemo(() => {
    if (synthetic) return synthetic;
    if (bulkEntry.status === "ready") {
      const titleOf = new Map<string, string>();
      for (const l of layers) for (const f of l.files) titleOf.set(f.path, l.title);
      return bulkEntry.files
        .map((f) => ({ ...f, layerTitle: titleOf.get(f.path) ?? "" }))
        .sort((a, b) => a.path.localeCompare(b.path));
    }
    return allChangedFiles(layers);
  }, [synthetic, bulkEntry, layers]);

  // Jump to the routed file: scroll immediately, then re-anchor as the card's
  // real content mounts and placeholder heights above it settle.
  const wrappers = useRef(new Map<string, HTMLDivElement>());
  useEffect(() => {
    if (!target) return;
    const scroll = () => wrappers.current.get(target)?.scrollIntoView({ block: "start" });
    scroll();
    const t1 = setTimeout(scroll, 150);
    const t2 = setTimeout(scroll, 400);
    return () => {
      clearTimeout(t1);
      clearTimeout(t2);
    };
  }, [target]);

  // With ?line=N (finding navigation, QALAMIO-73): once the card's canvas
  // registers, center that row and flash it. The card effect above keeps the
  // card itself in view while lazy mounts settle. Retries cover the gap
  // until the canvas mounts; giving up silently just leaves the card-top
  // view — the line may be in a collapsed range with no row to show.
  const routeLine = route.name === "files" ? route.line : undefined;
  useEffect(() => {
    if (!target || !routeLine) return;
    let tries = 0;
    let timer: number | undefined;
    const jump = () => {
      if (scrollToCanvasLine(target, routeLine, "center")) return;
      if (tries++ < 24) timer = window.setTimeout(jump, 250);
    };
    jump();
    return () => window.clearTimeout(timer);
  }, [target, routeLine]);

  // Publish the card display order so keyboard navigation (selection store)
  // walks the files top to bottom; unmounted cards are skipped by the
  // registry, matching the old DOM-only behavior.
  const filePaths = useMemo(() => files.map((f) => f.path), [files]);
  useEffect(() => {
    setCanvasFileOrder(filePaths);
  }, [filePaths]);

  // Vim-style keyboard navigation over the canvas rows: j/k or arrows move
  // the cursor (skipping collapsed bars, crossing files in display order),
  // shift+move extends a range the canvases tint across their whole row
  // model — including rows outside the painted window —, c/Enter comments
  // the cursor (or the selection), h/l collapse/expand the cursor's file,
  // Escape clears the range. Cursor + anchor live in the selection store;
  // the canvases paint the tints and scroll target rows via the jump
  // registry.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable)) return;
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const sel = getSelection();
      switch (e.key) {
        case "j":
        case "ArrowDown":
        case "k":
        case "ArrowUp": {
          const dir = e.key === "j" || e.key === "ArrowDown" ? 1 : -1;
          const next = step(sel.cursor, dir);
          if (!next) return;
          e.preventDefault();
          // Shift extends from the previous cursor; plain moves collapse
          // the range onto the new cursor.
          const anchor = e.shiftKey
            ? sel.anchor ?? sel.cursor ?? step(next, (-dir as 1 | -1)) ?? next
            : next;
          setSelection(next, anchor);
          scrollToCanvasLine(next.file, next.line, "nearest");
          return;
        }
        case "h":
        case "l": {
          if (!sel.cursor) return;
          e.preventDefault();
          setFileCollapsed(sel.cursor.file, e.key === "h");
          return;
        }
        case "c":
        case "Enter": {
          const cur = sel.cursor;
          const row = cur ? rowAt(cur) : null;
          if (!cur || !row || (row.kind !== "add" && row.kind !== "del")) return;
          const kind = row.kind;
          let endLine = cur.line;
          const a = sel.anchor;
          if (a && a.file === cur.file) {
            // Far end of the selection (same file): comment the whole range.
            const ai = rowIndexOf(cur.file, a);
            const ci = rowIndexOf(cur.file, cur);
            if (ai >= 0 && ci >= 0 && ai !== ci) {
              endLine = (ai > ci ? a : cur).line;
            }
          }
          openComposer(cur.file, cur.line, false, kind, Math.max(cur.line, endLine));
          e.preventDefault();
          return;
        }
        case "Escape":
          clearSelection();
          return;
        default:
          return;
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  return (
    <div className="flex h-full min-w-0 flex-1 flex-row bg-[#0d0d0f]">
      <div className="h-full min-w-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-[1500px] flex-col gap-3 p-4">
        <div className="flex justify-end">
          <DiffViewToggle />
        </div>
        {files.map((f, i) => (
          <div
            key={f.path}
            ref={(el) => {
              if (el) wrappers.current.set(f.path, el);
              else wrappers.current.delete(f.path);
            }}
            className="scroll-mt-[52px]"
          >
            <LazyMount estimate={(f.added + f.deleted) * 19 + 90}>
              <FileCard file={f} target={target === f.path} index={i} />
            </LazyMount>
          </div>
        ))}
        {files.length === 0 ? (
          <div className="flex h-[60vh] flex-col items-center justify-center text-txt-faint">
            <div className="text-sm">No changed files in this review scope</div>
          </div>
        ) : null}
        </div>
      </div>
      <SummariesRail files={files} />
    </div>
  );
}
