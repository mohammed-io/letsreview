import {
  useEffect,
  useMemo,
  useState,
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
} from "react";
import { navigate, useRoute } from "../router";
import { routeToHash } from "../types";
import { setUi, useUi } from "../store";
import { useStack } from "../lib/api";
import { allChangedFiles } from "../lib/layer-api";
import { unresolvedCount, useReview } from "../lib/feedback";
import { PipelineCard } from "./PipelineStatus";
import { Dot, IconBtn, Popover, SectionTitle } from "../ui/kit";
import {
  IconChevronDown,
  IconChevronRight,
  IconChevronUp,
  IconClock,
  IconComment,
  IconFile,
  IconGear,
  IconHome,
  IconLayers,
  IconList,
  IconPanel,
  IconPulse,
  IconSearch,
} from "../ui/icons";

const MIN_W = 256;
const MAX_W = 420;

/** Below this width the sidebar becomes a collapsible overlay drawer. */
function useIsNarrow() {
  const [narrow, setNarrow] = useState(
    () => window.matchMedia("(max-width: 1023px)").matches,
  );
  useEffect(() => {
    const mq = window.matchMedia("(max-width: 1023px)");
    const onChange = () => setNarrow(mq.matches);
    mq.addEventListener("change", onChange);
    return () => mq.removeEventListener("change", onChange);
  }, []);
  return narrow;
}

function pillCls(selected: boolean) {
  return `flex h-8 items-center gap-1.5 rounded-lg border px-3 text-sm transition-colors ${
    selected
      ? "border-ink-500 bg-ink-700 text-txt-hi"
      : "border-transparent text-txt-lo hover:bg-ink-800"
  }`;
}

function navRowCls(active: boolean) {
  return `flex items-center gap-2 rounded-lg px-2 py-1.5 text-sm transition-colors ${
    active ? "bg-ink-800 text-txt-hi" : "text-txt-mid hover:bg-ink-850"
  }`;
}

function MenuItem({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button
      onClick={onClick}
      className="block w-full rounded-lg px-2.5 py-1.5 text-left text-sm text-txt-mid hover:bg-ink-700 hover:text-txt-hi"
    >
      {label}
    </button>
  );
}

/** Flat list of every changed file — the sidebar body for the Files tab. */
function SidebarFileList() {
  const route = useRoute();
  const entry = useStack();
  const [query, setQuery] = useState("");
  const layers = entry.status === "ready" ? entry.stack.layers : [];
  const files = useMemo(() => allChangedFiles(layers), [layers]);
  // Word-by-word ordered match: every whitespace-separated token must match
  // the START of a path segment, and tokens are consumed left to right.
  // "frontend foobar" matches frontend/foobar and frontend/x/foobar, but not
  // foobar/frontend — the order of the words is the order of the segments.
  const matchesQuery = (path: string): boolean => {
    const tokens = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
    if (tokens.length === 0) return true;
    const segs = path.toLowerCase().split("/");
    let i = 0;
    for (const t of tokens) {
      let j = i;
      while (j < segs.length && !segs[j].startsWith(t)) j++;
      if (j >= segs.length) return false;
      i = j + 1;
    }
    return true;
  };
  const visible = useMemo(
    () => (query.trim() ? files.filter((f) => matchesQuery(f.path)) : files),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [files, query],
  );
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <input
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder="Search files…"
        className="sticky top-0 z-10 mb-0.5 w-full rounded-md border border-ink-700 bg-ink-900 px-2 py-1 text-xs text-txt-hi outline-none placeholder:text-txt-faint focus:border-ink-500"
      />
      {visible.map((f) => {
        const selected = route.name === "files" && route.file === f.path;
        const badge =
          f.status === "added"
            ? { text: "A", cls: "border-acc-green/40 text-acc-green" }
            : f.status === "modified"
              ? { text: "M", cls: "border-major/40 text-major" }
              : f.status === "renamed"
                ? { text: "R", cls: "border-acc-blue/40 text-acc-blue" }
                : f.status === "deleted"
                  ? { text: "D", cls: "border-crit/40 text-crit" }
                  : null;
        return (
          <button
            key={f.path}
            onClick={() =>
              navigate(routeToHash({ name: "files", file: f.path, projectID: route.projectID }))
            }
            title={`${f.path} — ${f.layerTitle}`}
            className={`flex h-7 w-full items-center gap-1.5 rounded-md px-2 text-left ${
              selected ? "bg-ink-800 text-txt-hi" : "text-txt-mid hover:bg-ink-850"
            }`}
          >
            <span className="min-w-0 flex-1 truncate text-[12.5px]">{f.path}</span>
            {badge ? (
              <span
                className={`flex h-4 w-4 shrink-0 items-center justify-center rounded border text-[10px] font-semibold ${badge.cls}`}
              >
                {badge.text}
              </span>
            ) : null}
          </button>
        );
      })}
      {visible.length === 0 ? (
        <div className="px-2 py-4 text-2xs text-txt-faint">No matching files</div>
      ) : null}
    </div>
  );
}

function ToolRow({
  icon,
  label,
  sub,
  chevron,
  children,
}: {
  icon: ReactNode;
  label: string;
  sub?: string;
  chevron: ReactNode;
  children: (close: () => void) => ReactNode;
}) {
  return (
    <Popover
      width={190}
      button={(_open, toggle) => (
        <button
          onClick={toggle}
          className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left hover:bg-ink-850"
        >
          <span className="shrink-0 text-txt-lo">{icon}</span>
          <span className="min-w-0 flex-1">
            <span className="block truncate text-[13px] text-txt-hi">
              {label}
            </span>
            {sub ? (
              <span className="block text-2xs text-txt-faint">{sub}</span>
            ) : null}
          </span>
          <span className="shrink-0">{chevron}</span>
        </button>
      )}
    >
      {children}
    </Popover>
  );
}

export default function Sidebar() {
  const { sidebarOpen, sidebarWidth } = useUi();
  const route = useRoute();
  const entry = useStack();
  const review = useReview();
  const isNarrow = useIsNarrow();
  // On narrow screens the sidebar is closed by default and opens as an
  // overlay drawer; on desktop the persisted ui.sidebarOpen applies.
  const [mobileOpen, setMobileOpen] = useState(false);
  const open = isNarrow ? mobileOpen : sidebarOpen;
  const toggle = () =>
    isNarrow ? setMobileOpen((v) => !v) : setUi({ sidebarOpen: !sidebarOpen });
  // Navigate + dismiss the drawer, even when the target equals the current
  // route (the routeKey effect only fires on real route changes).
  const go = (hash: string) => {
    if (isNarrow) setMobileOpen(false);
    navigate(hash);
  };

  // Close the overlay after any navigation so it never covers the content
  // the user just asked for. Primitive deps: useRoute returns a fresh route
  // object per render, so depending on it would fire every time.
  const routeKey = route.name === "layer" ? `layer:${route.layerId}` : route.name;
  useEffect(() => {
    if (isNarrow) setMobileOpen(false);
  }, [routeKey, isNarrow]);

  const layers = entry.status === "ready" ? entry.stack.layers : [];
  const currentLayerId = route.name === "layer" ? route.layerId : 1;
  const filesSelected = route.name === "files";
  const layersSelected = route.name === "layer";
  const pending = unresolvedCount(review.feedback);

  const startDrag = (e: ReactPointerEvent<HTMLDivElement>) => {
    e.preventDefault();
    const startX = e.clientX;
    const startW = sidebarWidth;
    document.body.style.userSelect = "none";
    const onMove = (ev: PointerEvent) => {
      const w = Math.min(MAX_W, Math.max(MIN_W, startW + (ev.clientX - startX)));
      setUi({ sidebarWidth: w });
    };
    const onUp = () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
      document.body.style.userSelect = "";
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
  };

  if (!open) {
    return (
      <aside className="flex h-full w-12 shrink-0 flex-col items-center gap-1 border-r border-ink-700 bg-ink-950 py-2">
        <IconBtn label="Expand sidebar" onClick={toggle}>
          <IconPanel />
        </IconBtn>
        <IconBtn label="Search" onClick={() => setUi({ searchOpen: true })}>
          <IconSearch />
        </IconBtn>
      </aside>
    );
  }

  return (
    <>
      {isNarrow ? (
        <div
          onClick={toggle}
          className="fixed inset-0 z-[55] bg-black/50"
          aria-hidden
        />
      ) : null}
      <aside
        className={
          isNarrow
            ? "fixed inset-y-0 left-0 z-[60] flex h-full flex-col border-r border-ink-700 bg-ink-950 shadow-pop"
            : "relative flex h-full shrink-0 flex-col border-r border-ink-700 bg-ink-950"
        }
        style={{ width: isNarrow ? `min(${sidebarWidth}px, 85vw)` : sidebarWidth }}
      >
      <div className="flex items-center gap-2 p-2">
        <button
          onClick={() =>
            go(routeToHash({ name: "layer", layerId: currentLayerId, projectID: route.projectID }))
          }
          className={pillCls(layersSelected)}
        >
          <IconLayers size={14} />
          Layers
        </button>
        <button
          onClick={() => go(routeToHash({ name: "files", projectID: route.projectID }))}
          className={pillCls(filesSelected)}
        >
          <IconFile size={14} />
          Files
        </button>
        <div className="ml-auto flex items-center gap-1">
          <IconBtn label="Search" onClick={() => setUi({ searchOpen: true })}>
            <IconSearch />
          </IconBtn>
          <IconBtn
            label={isNarrow ? "Close sidebar" : "Collapse sidebar"}
            onClick={toggle}
          >
            <IconPanel />
          </IconBtn>
        </div>
      </div>

      <nav className="flex flex-col gap-0.5 px-2">
        <button
          onClick={() => go(routeToHash({ name: "overview", projectID: route.projectID }))}
          className={navRowCls(route.name === "overview")}
        >
          <IconHome size={15} className="shrink-0" />
          <span>Overview</span>
          {route.name === "overview" ? (
            <span className="ml-auto rounded-full bg-acc-green/15 px-2 py-px text-2xs font-semibold text-acc-green">
              Open
            </span>
          ) : null}
        </button>
        <button
          onClick={() => go(routeToHash({ name: "blast", projectID: route.projectID }))}
          className={navRowCls(route.name === "blast")}
        >
          <IconPulse
            size={15}
            className={`shrink-0 ${
              entry.status === "ready" && entry.stack.securityConcerns.length > 0
                ? "animate-pulse text-crit"
                : ""
            }`}
          />
          <span>Security blast radius</span>
        </button>
        <button
          onClick={() => go(routeToHash({ name: "pipeline", projectID: route.projectID }))}
          className={navRowCls(route.name === "pipeline")}
        >
          <IconList size={15} className="shrink-0" />
          <span>Pipeline</span>
        </button>
      </nav>

      <div className="mt-3 flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto px-2 pb-2">
        <PipelineCard />
        {route.name === "files" ? (
          <SidebarFileList />
        ) : (
          layers.map((layer) => {
          const active = route.name === "layer" && route.layerId === layer.id;
          // Severity tone for the whole entry: red when the layer carries
          // critical/major findings, yellow for minor/trivial ones, and the
          // default gray look when it carries none.
          const serious = (layer.critical ?? 0) + (layer.major ?? 0);
          const mild = (layer.minor ?? 0) + (layer.trivial ?? 0);
          const tone = serious > 0 ? "#f16a5f" : mild > 0 ? "#e3b341" : null;
          return (
            <button
              key={layer.id}
              onClick={() =>
                go(routeToHash({ name: "layer", layerId: layer.id, projectID: route.projectID }))
              }
              className={`w-full rounded-lg border-l-2 px-2 py-1.5 text-left transition-colors ${
                active ? "bg-ink-800" : "hover:bg-ink-850"
              }`}
              style={tone ? { borderLeftColor: tone } : undefined}
            >
              <div className="flex items-center gap-2">
                <span
                  className={`flex h-5 w-5 shrink-0 items-center justify-center rounded border text-2xs ${
                    tone ? "" : "border-ink-500 text-txt-lo"
                  }`}
                  style={
                    tone
                      ? { borderColor: tone, color: tone, background: `${tone}14` }
                      : undefined
                  }
                >
                  {layer.id}
                </span>
                <span className="truncate text-[13.5px] text-txt-hi">
                  {layer.title}
                </span>
              </div>
              <div className="mt-1 flex items-center gap-1.5 pl-7 text-2xs">
                <span className="whitespace-nowrap rounded border border-ink-600 bg-ink-800 px-1.5 py-px text-txt-lo">
                  {layer.files.length} files
                </span>
                {(() => {
                  const added = layer.files.reduce((s, f) => s + (f.added ?? 0), 0);
                  const deleted = layer.files.reduce((s, f) => s + (f.deleted ?? 0), 0);
                  return (
                    <span
                      className="whitespace-nowrap font-mono"
                      title={`${added} additions, ${deleted} deletions`}
                    >
                      <span className="text-acc-green">+{added}</span>{" "}
                      <span className="text-crit">−{deleted}</span>
                    </span>
                  );
                })()}
                {(() => {
                  const serious = (layer.critical ?? 0) + (layer.major ?? 0);
                  const minor = layer.minor ?? 0;
                  const seriousNode = serious > 0 ? (
                    <span
                      className="flex items-center gap-1 font-medium text-crit"
                      title={`${serious} critical/major finding${serious === 1 ? "" : "s"}`}
                    >
                      <Dot color="#f16a5f" label="Critical and major findings" />
                      {serious}
                    </span>
                  ) : null;
                  const minorNode = minor > 0 ? (
                    <span
                      className="flex items-center gap-1 text-txt-hi"
                      title={`${minor} minor finding${minor === 1 ? "" : "s"}`}
                    >
                      <Dot color="#e6e6e6" label="Minor findings" />
                      {minor}
                    </span>
                  ) : null;
                  return (
                    <>
                      {seriousNode}
                      {minorNode}
                    </>
                  );
                })()}
              </div>
            </button>
          );
          })
        )}
      </div>

      <div className="border-t border-ink-800 px-2 pb-2">
        <SectionTitle>Review Tools</SectionTitle>
        <div className="flex flex-col gap-0.5">
          <button
            onClick={() => go(routeToHash({ name: "comments", projectID: route.projectID }))}
            className={`flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left hover:bg-ink-850 ${
              route.name === "comments" ? "bg-ink-800" : ""
            }`}
          >
            <span className="shrink-0 text-txt-lo">
              <IconComment size={15} />
            </span>
            <span className="min-w-0 flex-1">
              <span className="block truncate text-[13px] text-txt-hi">Your comments</span>
              <span className="block text-2xs text-txt-faint">
                {review.status === "ready"
                  ? `${pending} unresolved · ${review.feedback.length} total`
                  : "No session"}
              </span>
            </span>
            <IconChevronRight size={12} className="shrink-0 text-txt-faint" />
          </button>
          <button
            onClick={() => go(routeToHash({ name: "history", projectID: route.projectID }))}
            className={`flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left hover:bg-ink-850 ${
              route.name === "history" ? "bg-ink-800" : ""
            }`}
          >
            <span className="shrink-0 text-txt-lo">
              <IconClock size={15} />
            </span>
            <span className="min-w-0 flex-1">
              <span className="block truncate text-[13px] text-txt-hi">Review history</span>
              <span className="block text-2xs text-txt-faint">Saved in the review database</span>
            </span>
            <IconChevronRight size={12} className="shrink-0 text-txt-faint" />
          </button>
          <ToolRow
            icon={<IconGear size={15} />}
            label="Settings"
            chevron={
              <span className="flex flex-col leading-none text-txt-faint">
                <IconChevronUp size={10} />
                <IconChevronDown size={10} />
              </span>
            }
          >
            {(close) => (
              <>
                <MenuItem
                  label="Providers"
                  onClick={() => {
                    close();
                    navigate("#/settings");
                  }}
                />
                <MenuItem label="Preferences" onClick={close} />
                <MenuItem
                  label="Keyboard shortcuts"
                  onClick={() => {
                    close();
                    setUi({ searchOpen: true });
                  }}
                />
              </>
            )}
          </ToolRow>
        </div>
      </div>

      {!isNarrow ? (
        <div
          onPointerDown={startDrag}
          className="absolute inset-y-0 right-0 z-10 w-1 cursor-col-resize hover:bg-ink-600"
        />
      ) : null}
      </aside>
    </>
  );
}
