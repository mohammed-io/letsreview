import type { PointerEvent as ReactPointerEvent, ReactNode } from "react";
import { navigate, useRoute } from "../router";
import { routeToHash } from "../types";
import { setUi, useUi } from "../store";
import { useStack } from "../lib/api";
import { unresolvedCount, useReview } from "../lib/feedback";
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
  IconPanel,
  IconPulse,
  IconSearch,
} from "../ui/icons";

const MIN_W = 256;
const MAX_W = 420;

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

  const layers = entry.status === "ready" ? entry.stack.layers : [];
  const currentLayerId =
    route.name === "layer" || route.name === "files" ? route.layerId : 1;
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

  if (!sidebarOpen) {
    return (
      <div className="flex h-full w-12 shrink-0 flex-col items-center gap-1 border-r border-ink-700 bg-ink-950 py-2">
        <IconBtn label="Expand sidebar" onClick={() => setUi({ sidebarOpen: true })}>
          <IconPanel />
        </IconBtn>
        <IconBtn label="Search" onClick={() => setUi({ searchOpen: true })}>
          <IconSearch />
        </IconBtn>
      </div>
    );
  }

  return (
    <div
      className="relative flex h-full shrink-0 flex-col border-r border-ink-700 bg-ink-950"
      style={{ width: sidebarWidth }}
    >
      <div className="flex items-center gap-2 p-2">
        <button
          onClick={() =>
            navigate(routeToHash({ name: "layer", layerId: currentLayerId }))
          }
          className={pillCls(layersSelected)}
        >
          <IconLayers size={14} />
          Layers
        </button>
        <button
          onClick={() =>
            navigate(routeToHash({ name: "files", layerId: currentLayerId }))
          }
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
            label="Collapse sidebar"
            onClick={() => setUi({ sidebarOpen: false })}
          >
            <IconPanel />
          </IconBtn>
        </div>
      </div>

      <nav className="flex flex-col gap-0.5 px-2">
        <button
          onClick={() => navigate(routeToHash({ name: "overview" }))}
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
          onClick={() => navigate(routeToHash({ name: "blast" }))}
          className={navRowCls(route.name === "blast")}
        >
          <IconPulse size={15} className="shrink-0" />
          <span>Security blast radius</span>
        </button>
      </nav>

      <div className="mt-3 flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto px-2 pb-2">
        {layers.map((layer) => {
          const active =
            (route.name === "layer" || route.name === "files") &&
            route.layerId === layer.id;
          return (
            <button
              key={layer.id}
              onClick={() =>
                navigate(routeToHash({ name: "layer", layerId: layer.id }))
              }
              className={`w-full rounded-lg px-2 py-1.5 text-left transition-colors ${
                active ? "bg-ink-800" : "hover:bg-ink-850"
              }`}
            >
              <div className="flex items-center gap-2">
                <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded border border-ink-500 text-2xs text-txt-lo">
                  {layer.id}
                </span>
                <span className="truncate text-[13.5px] text-txt-hi">
                  {layer.title}
                </span>
              </div>
              <div className="mt-1 flex items-center gap-1.5 pl-7 text-2xs">
                <span className="whitespace-nowrap rounded border border-ink-600 bg-ink-800 px-1.5 py-px text-txt-lo">
                  {layer.files.length} files touched
                </span>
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
        })}
      </div>

      <div className="border-t border-ink-800 px-2 pb-2">
        <SectionTitle>Review Tools</SectionTitle>
        <div className="flex flex-col gap-0.5">
          <ToolRow
            icon={<IconComment size={15} />}
            label="Your comments"
            sub={
              review.status === "ready"
                ? `${pending} unresolved · ${review.feedback.length} total`
                : "No session"
            }
            chevron={<IconChevronRight size={12} className="text-txt-faint" />}
          >
            {() => (
              <div className="px-2.5 py-1.5 text-2xs text-txt-lo">
                Click a diff line to comment. Submit review sends unresolved
                comments to the agent, which resolves each one after applying
                the fix.
              </div>
            )}
          </ToolRow>
          <ToolRow
            icon={<IconClock size={15} />}
            label="Review history"
            sub="This session"
            chevron={<IconChevronRight size={12} className="text-txt-faint" />}
          >
            {(close) => (
              <>
                <MenuItem label="Latest review" onClick={close} />
                <MenuItem label="Initial review" onClick={close} />
              </>
            )}
          </ToolRow>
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

      <div
        onPointerDown={startDrag}
        className="absolute inset-y-0 right-0 z-10 w-1 cursor-col-resize hover:bg-ink-600"
      />
    </div>
  );
}
