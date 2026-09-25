import { useMemo, useState } from "react";
import type { ReactNode } from "react";
import { navigate, useRoute } from "../router";
import { routeToHash } from "../types";
import { setUi, useUi } from "../store";
import { useStack } from "../lib/api";
import { Kbd } from "../ui/kit";
import { IconFile, IconSearch } from "../ui/icons";

const close = () => setUi({ searchOpen: false });

function ListLabel({ children }: { children: ReactNode }) {
  return (
    <div className="px-2 pb-1 pt-2 text-2xs font-semibold uppercase tracking-wider text-txt-faint">
      {children}
    </div>
  );
}

function Tag({ children }: { children: ReactNode }) {
  return (
    <span className="whitespace-nowrap rounded border border-ink-600 bg-ink-750 px-1.5 py-px text-2xs text-txt-faint">
      {children}
    </span>
  );
}

export default function SearchModal() {
  const { searchOpen } = useUi();
  const route = useRoute();
  const entry = useStack();
  const [query, setQuery] = useState("");
  const q = query.trim().toLowerCase();
  const layers = entry.status === "ready" ? entry.stack.layers : [];

  const layerMatches = useMemo(
    () => (q ? layers.filter((l) => l.title.toLowerCase().includes(q)) : layers),
    [q, layers],
  );

  const fileMatches = useMemo(() => {
    const out: { layerId: number; path: string }[] = [];
    for (const l of layers) {
      for (const f of l.files) {
        if (!q || f.path.toLowerCase().includes(q)) {
          out.push({ layerId: l.id, path: f.path });
          if (out.length >= 12) return out;
        }
      }
    }
    return out;
  }, [q, layers]);

  if (!searchOpen) return null;

  return (
    <div className="fixed inset-0 z-[100] bg-black/60" onClick={close}>
      <div
        onClick={(e) => e.stopPropagation()}
        className="mx-auto mt-[12vh] w-[560px] animate-popIn rounded-xl border border-ink-500 bg-ink-800 shadow-float"
      >
        <div className="flex items-center gap-2.5 border-b border-ink-700 px-3.5">
          <IconSearch size={16} className="shrink-0 text-txt-faint" />
          <input
            autoFocus
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") close();
            }}
            placeholder="Search files and layers…"
            className="h-12 w-full bg-transparent text-sm text-txt-hi outline-none placeholder:text-txt-faint"
          />
          <Kbd>esc</Kbd>
        </div>
        <div className="max-h-[52vh] overflow-y-auto p-1.5">
          {layerMatches.length > 0 ? <ListLabel>Layers</ListLabel> : null}
          {layerMatches.map((l) => (
            <button
              key={l.id}
              onClick={() => {
                navigate(routeToHash({ name: "layer", layerId: l.id, projectID: route.projectID }));
                close();
              }}
              className="flex w-full items-center gap-2.5 rounded-lg px-2 py-2 text-left hover:bg-ink-700"
            >
              <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded border border-ink-500 text-2xs text-txt-lo">
                {l.id}
              </span>
              <span className="truncate text-sm text-txt-hi">{l.title}</span>
              <span className="ml-auto shrink-0">
                <Tag>Layer</Tag>
              </span>
            </button>
          ))}

          {fileMatches.length > 0 ? <ListLabel>Files</ListLabel> : null}
          {fileMatches.map((f) => (
            <button
              key={`${f.layerId}:${f.path}`}
              onClick={() => {
                navigate(routeToHash({ name: "files", file: f.path, projectID: route.projectID }));
                close();
              }}
              className="flex w-full items-center gap-2.5 rounded-lg px-2 py-1.5 text-left hover:bg-ink-700"
            >
              <IconFile size={14} className="shrink-0 text-txt-faint" />
              <span className="truncate font-mono text-xs text-txt-mid">
                {f.path}
              </span>
              <span className="ml-auto shrink-0">
                <Tag>Layer {f.layerId}</Tag>
              </span>
            </button>
          ))}

          {layerMatches.length === 0 && fileMatches.length === 0 ? (
            <div className="px-3 py-6 text-center text-sm text-txt-faint">
              No results for &ldquo;{query}&rdquo;
            </div>
          ) : null}
        </div>
      </div>
    </div>
  );
}
