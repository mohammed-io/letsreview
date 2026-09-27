import { useEffect, useRef, useState } from "react";
import { useLayer } from "../lib/layer-api";
import { navigate, useRoute } from "../router";
import { routeToHash } from "../types";
import { setUi, useUi } from "../store";
import {
  IconCheck,
  IconDiagram,
  IconExpand,
  IconFile,
  IconList,
  IconSpinner,
  IconX,
} from "../ui/icons";
import { IconBtn } from "../ui/kit";
import { DiffViewToggle } from "../components/DiffViewToggle";
import { EmptyPassHint, PipelineBanner, PreviousRunNotice } from "../components/PipelineStatus";
import { DiagramsView } from "./layer/DiagramsView";
import { FilesView } from "./layer/DiffViewer";
import { FilePager } from "./layer/FilePager";
import SummariesRail from "./layer/SummariesRail";

// ---------- segmented Files/Diagrams toggle ----------

function Segmented({
  view,
  onChange,
  diagramCount,
}: {
  view: "files" | "diagrams";
  onChange: (v: "files" | "diagrams") => void;
  diagramCount: number;
}) {
  const btn = (active: boolean) =>
    `flex h-7 items-center gap-1.5 rounded-md px-3 text-sm transition-colors ${
      active ? "bg-ink-600 text-txt-hi" : "text-txt-lo hover:text-txt-mid"
    }`;
  return (
    <div className="flex shrink-0 rounded-lg border border-ink-600 p-0.5">
      <button type="button" className={btn(view === "files")} onClick={() => onChange("files")}>
        <IconFile size={13} />
        Files
      </button>
      <button
        type="button"
        className={btn(view === "diagrams")}
        onClick={() => onChange("diagrams")}
      >
        <IconDiagram size={13} />
        Diagrams
      </button>
      {view === "diagrams" && (
        <span className="ml-1.5 self-center whitespace-nowrap rounded border border-ink-600 px-1.5 text-2xs text-txt-lo">
          {diagramCount} diagrams
        </span>
      )}
    </div>
  );
}

// ---------- layer page ----------

export default function LayerPage({ layerId }: { layerId: number }) {
  const ui = useUi();
  const route = useRoute();
  const scrollRef = useRef<HTMLDivElement | null>(null);
  // Topmost visible file card (files view) — drives the summaries rail's
  // scroll sync.
  const [activeFileIndex, setActiveFileIndex] = useState<number | null>(null);

  const entry = useLayer(layerId);
  const layer = entry.status === "ready" ? entry.layer : undefined;

  useEffect(() => {
    if (ui.layerView === "diagrams" || entry.status !== "ready") return;
    const el = scrollRef.current;
    if (!el) return;
    const onScroll = () => {
      const cards = el.querySelectorAll<HTMLElement>("[data-lr-file-index]");
      let current: number | null = null;
      // The sticky toolbar (~44px) hides card tops; a card counts as
      // active once its top crosses under it.
      const line = el.getBoundingClientRect().top + 56;
      cards.forEach((c) => {
        if (c.getBoundingClientRect().top <= line) {
          current = Number(c.dataset.lrFileIndex);
        }
      });
      setActiveFileIndex(current);
    };
    el.addEventListener("scroll", onScroll, { passive: true });
    onScroll();
    return () => el.removeEventListener("scroll", onScroll);
  }, [ui.layerView, entry.status]);
  if (entry.status !== "ready" || !layer) {
    return (
      <div className="flex h-full min-w-0 flex-1 flex-col items-center justify-center gap-3 bg-[#0d0d0f]">
        {entry.status === "error" ? (
          <div className="text-sm text-txt-faint">Layer not found</div>
        ) : (
          <>
            <div className="flex items-center gap-2 rounded-full border border-ink-600 bg-ink-800 px-3 py-1.5 text-xs text-txt-mid">
              <IconSpinner size={13} />
              Loading layer diff
            </div>
            <div className="mt-2 w-full max-w-3xl space-y-2 px-6 opacity-60">
              {[72, 46, 58, 34].map((w, i) => (
                <div key={i} className="flex gap-2">
                  <div className="hatch h-5 rounded" style={{ width: `${w}%` }} />
                  <div
                    className="animate-shimmer rounded bg-diff-addBg"
                    style={{ width: `${100 - w - 12}%` }}
                  />
                </div>
              ))}
            </div>
          </>
        )}
      </div>
    );
  }

  const routeView = route.name === "layer" ? route.view : undefined;
  const view = routeView === "diagrams" ? "diagrams" : ui.layerView;
  const fileIndex = route.name === "layer" ? route.fileIndex : undefined;
  const count = layer.files.length;
  const cur = fileIndex != null ? Math.min(Math.max(fileIndex, 0), count - 1) : 0;

  const setView = (v: "files" | "diagrams") => {
    setUi({ layerView: v });
    navigate(
      routeToHash({
        name: "layer",
        layerId,
        view: v === "diagrams" ? "diagrams" : undefined,
        projectID: route.projectID,
      }),
    );
  };

  const gotoFile = (i: number) =>
    navigate(routeToHash({ name: "layer", layerId, fileIndex: i, projectID: route.projectID }));

  return (
    <div className="relative flex h-full min-w-0 flex-1 flex-row bg-[#0d0d0f]">
      <div ref={scrollRef} className="cs-content-plane min-w-0 flex-1 overflow-y-auto">
        {/* header — scrolls away with the content */}
        <div className="px-6 pb-3 pt-5">
          <h1 className="text-[22px] font-bold text-txt-hi">{layer.title}</h1>
          <p className="mt-2 max-w-[900px] text-[15px] leading-relaxed text-txt-mid">
            {layer.description}
          </p>
          <div
            className="mt-1.5 font-mono text-xs"
            title="Lines added / removed across this layer's files"
          >
            <span className="text-[#7ee2a8]">+{layer.additions}</span>{" "}
            <span className="text-[#f1998f]">−{layer.deletions}</span>
          </div>
        </div>

        {/* sticky toolbar */}
        <div className="sticky top-0 z-30 flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-ink-700 bg-[#131316]/95 px-6 py-2 backdrop-blur">
          <Segmented view={view} onChange={setView} diagramCount={layer.diagrams.length} />
          {view === "files" && <DiffViewToggle />}
          {view === "files" && count > 0 && (
            <FilePager files={layer.files} index={cur} onPick={gotoFile} />
          )}
          <div className="ml-auto flex shrink-0 gap-1">
            <IconBtn label="Settings">
              <IconList size={15} />
            </IconBtn>
            <IconBtn label="Expand all">
              <IconExpand size={15} />
            </IconBtn>
            <IconBtn label="Mark all viewed">
              <IconCheck size={15} />
            </IconBtn>
            <IconBtn label="Collapse all">
              <IconX size={15} />
            </IconBtn>
          </div>
        </div>

        {view === "diagrams" ? (
          <>
            <PipelineBanner passName="diagrams" what="Diagrams" />
            {layer.diagrams.length === 0 ? (
              <EmptyPassHint passName="diagrams" what="diagrams" label="Generate diagrams" />
            ) : null}
            <DiagramsView diagrams={layer.diagrams} />
          </>
        ) : (
          <>
            <PipelineBanner passName="describe" what="Summaries" />
            <PipelineBanner passName="review" what="Review findings" />
            {layer.files.reduce((n, f) => n + (f.hunkSummaries?.length ?? 0), 0) === 0 ? (
              <EmptyPassHint passName="describe" what="per-line summaries" label="Generate summaries" />
            ) : null}
            {layer.findings === 0 ? (
              <EmptyPassHint passName="review" what="review findings" label="Generate findings" />
            ) : null}
            <PreviousRunNotice passName="layers" what="layers" />
            <FilesView layer={layer} fileIndex={fileIndex} />
          </>
        )}
      </div>
      {view === "files" ? (
        <SummariesRail files={layer.files} activeIndex={activeFileIndex} />
      ) : null}
    </div>
  );
}
