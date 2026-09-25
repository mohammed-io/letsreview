import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useStack } from "../lib/api";
import { allChangedFiles, useStackFiles } from "../lib/layer-api";
import { useRoute } from "../router";
import { openComposer } from "../lib/feedback";
import { bigDiffFiles } from "../components/canvas/bigdiff";
import { FileCard } from "./layer/DiffViewer";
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

  // Vim-style keyboard navigation over diff rows: j/k or arrows move the
  // cursor, shift+move selects a range, c/Enter comments the cursor (or the
  // selection), h/l jump to the previous/next file, Escape clears selection.
  // Canvas rows mount only inside the painted window, so the cursor and
  // selection are tracked by element identity and re-resolved against the
  // mounted rows on every key — indices would drift as the window slides.
  const cursorRow = useRef<HTMLElement | null>(null);
  const anchorRow = useRef<HTMLElement | null>(null);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.isContentEditable)) return;
      if (e.metaKey || e.ctrlKey || e.altKey) return;
      const main = document.querySelector("main");
      if (!main) return;
      const rows = [...main.querySelectorAll<HTMLElement>("[data-kbd-line]")];
      if (rows.length === 0) return;
      const idxOf = (el: HTMLElement | null) => (el ? rows.indexOf(el) : -1);

      const prev = Math.max(0, idxOf(cursorRow.current));
      let idx = prev;
      switch (e.key) {
        case "j":
        case "ArrowDown":
          idx = Math.min(prev + 1, rows.length - 1);
          break;
        case "k":
        case "ArrowUp":
          idx = Math.max(prev - 1, 0);
          break;
        case "h": {
          const f = rows[prev].getAttribute("data-kbd-file");
          while (idx > 0 && rows[idx].getAttribute("data-kbd-file") === f) idx--;
          break;
        }
        case "l": {
          const f = rows[prev].getAttribute("data-kbd-file");
          while (idx < rows.length - 1 && rows[idx].getAttribute("data-kbd-file") === f) idx++;
          break;
        }
        case "c":
        case "Enter": {
          const el = rows[prev];
          const kind = el.getAttribute("data-kbd-kind");
          if (kind !== "add" && kind !== "del") return;
          const file = el.getAttribute("data-kbd-file") ?? "";
          const line = Number(el.getAttribute("data-kbd-line")) || 0;
          let endLine = line;
          const a = idxOf(anchorRow.current);
          if (a >= 0 && a !== prev) {
            const lo = Math.min(a, prev);
            const hi = Math.max(a, prev);
            if (
              rows[lo].getAttribute("data-kbd-file") === file &&
              rows[hi].getAttribute("data-kbd-file") === file
            ) {
              endLine = Number(rows[hi].getAttribute("data-kbd-line")) || line;
            }
          }
          openComposer(file, line, false, kind, Math.max(line, endLine));
          e.preventDefault();
          return;
        }
        case "Escape":
          anchorRow.current = null;
          rows.forEach((el) => el.classList.remove("kbd-range"));
          return;
        default:
          return;
      }
      e.preventDefault();
      cursorRow.current = rows[idx] ?? null;
      if (e.shiftKey) {
        if (!anchorRow.current) anchorRow.current = rows[prev] ?? null;
      } else {
        anchorRow.current = cursorRow.current;
      }
      const a = idxOf(anchorRow.current);
      const lo = Math.min(a < 0 ? idx : a, idx);
      const hi = Math.max(a < 0 ? idx : a, idx);
      rows.forEach((el, i) => {
        el.classList.toggle("kbd-cursor", i === idx);
        el.classList.toggle("kbd-range", i >= lo && i <= hi && i !== idx);
      });
      rows[idx]?.scrollIntoView({ block: "nearest" });
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  return (
    <div className="flex h-full min-w-0 flex-1 flex-row bg-[#0d0d0f]">
      <div className="h-full min-w-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-[1500px] flex-col gap-3 p-4">
        {files.map((f) => (
          <div
            key={f.path}
            ref={(el) => {
              if (el) wrappers.current.set(f.path, el);
              else wrappers.current.delete(f.path);
            }}
            className="scroll-mt-[52px]"
          >
            <LazyMount estimate={(f.added + f.deleted) * 19 + 90}>
              <FileCard file={f} target={target === f.path} />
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
