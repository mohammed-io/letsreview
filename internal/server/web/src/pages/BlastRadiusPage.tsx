import { useEffect, useMemo, useState } from "react";
import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge,
  type Node,
  type NodeProps,
  useEdgesState,
  useNodesState,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";
import { navigate, useRoute } from "../router";
import { useStack } from "../lib/api";
import { formatDuration, usePipeline } from "../lib/pipeline";
import { PipelineBanner } from "../components/PipelineStatus";
import type { BlastEdge, BlastNode, Layer, SecurityConcern } from "../types";
import { routeToHash } from "../types";
import {
  IconArrowUpRight,
  IconCheck,
  IconChevronDown,
  IconCollapse,
  IconCopy,
  IconExpand,
  IconLayers,
  IconFile,
  IconSearch,
  IconShield,
  IconShieldAlert,
  IconSpinner,
  IconX,
} from "../ui/icons";
import { Chip, Dot } from "../ui/kit";

const EDGE_COLOR: Record<string, string> = {
  changed: "#3fb970bb",
  upstream: "#3fb97077",
  downstream: "#60a5fa88",
  impacted: "#f16a5f99",
};

const IMPACT_LABEL: Record<string, string> = {
  changed: "Changed",
  upstream: "Upstream",
  downstream: "Downstream",
  impacted: "Potentially impacted",
};

type LayerNodeData = {
  kind: "layer";
  cardTitle: string;
  sub?: string;
  lines?: number;
  tags?: string[];
  dependents?: number;
  security?: string[];
  stack?: number;
  impact?: string;
  filePath?: string;
  layerId?: number;
  why?: string;
  files?: { path: string; added: number; deleted: number }[];
  expanded: boolean;
  dimmed: boolean;
  selected: boolean;
  risk: number;
  onSelect: (id: string) => void;
  onToggleExpand: (id: string) => void;
};

type FileNodeData = {
  kind: "file";
  cardTitle: string;
  sub?: string;
  lines?: number;
  impact?: string;
  filePath?: string;
  layerId?: number;
  why?: string;
  dimmed: boolean;
  selected: boolean;
  risk: number;
  onSelect: (id: string) => void;
};

type BlastFlowNode = Node<LayerNodeData | FileNodeData>;

function riskScore(n: BlastNode): number {
  const sec = (n.security?.length ?? 0) * 24;
  const dep = (n.dependents ?? 0) * 3;
  const lines = (n.lines ?? 0) / 220;
  const impacted = n.impact === "impacted" ? 12 : 0;
  return sec + dep + lines + impacted;
}

function overallRisk(concerns: SecurityConcern[], nodes: BlastNode[]): { label: string; tone: "red" | "orange" | "yellow" | "green" } {
  if (concerns.some((c) => c.severity === "Critical")) return { label: "Critical risk", tone: "red" };
  if (concerns.some((c) => c.severity === "High")) return { label: "High risk", tone: "red" };
  if (nodes.some((n) => n.impact === "impacted")) return { label: "Medium risk", tone: "orange" };
  if (concerns.length > 0 || nodes.length > 0) return { label: "Low risk", tone: "yellow" };
  return { label: "No signal", tone: "green" };
}

function tidyPositions(nodes: BlastNode[]): Map<string, { x: number; y: number }> {
  // Column layout CodeRabbit-style: upstream left, changed center,
  // downstream right, impacted far right. Within a column, stack by risk.
  const cols: Record<string, BlastNode[]> = { upstream: [], changed: [], downstream: [], impacted: [] };
  for (const n of nodes) {
    const key = n.kind === "layer" ? "changed" : (n.impact ?? "changed");
    (cols[key] ?? cols.changed).push(n);
  }
  for (const k of Object.keys(cols)) cols[k].sort((a, b) => riskScore(b) - riskScore(a));
  const xOf: Record<string, number> = { upstream: 60, changed: 480, downstream: 900, impacted: 1280 };
  const out = new Map<string, { x: number; y: number }>();
  for (const [col, list] of Object.entries(cols)) {
    list.forEach((n, i) => {
      const w = n.kind === "layer" ? 250 : 200;
      void w;
      out.set(n.id, { x: xOf[col] ?? 480, y: 40 + i * (n.kind === "layer" ? 280 : 170) });
    });
  }
  return out;
}

function LinesChip({ lines }: { lines?: number }) {
  if (lines == null) return null;
  return (
    <span className="shrink-0 rounded border border-ink-500 bg-ink-750 px-1 font-mono text-[10px] text-txt-lo">
      {lines} ▤
    </span>
  );
}

function SecurityRow({ ids, onPick }: { ids: string[]; onPick?: (id: string) => void }) {
  return (
    <div className="mt-1.5 flex flex-wrap items-center gap-1">
      <span className="inline-flex items-center gap-0.5 rounded border border-[#f16a5f40] bg-[#f16a5f14] px-1 py-px text-[10px] text-[#f1998f]">
        <IconShield size={10} className="shrink-0" /> Security
      </span>
      {ids.map((f) => (
        <button
          key={f}
          onClick={(e) => {
            e.stopPropagation();
            onPick?.(f);
          }}
          title={onPick ? `Focus ${f}` : f}
          className="rounded border border-[#f16a5f40] px-1 py-px font-mono text-[10px] text-[#f1998f] hover:bg-[#f16a5f22]"
        >
          {f}
        </button>
      ))}
    </div>
  );
}

function LayerCard({ data, id }: { data: LayerNodeData; id: string }) {
  const sec = data.security && data.security.length > 0;
  return (
    <div className="relative w-full" style={{ opacity: data.dimmed ? 0.32 : 1 }}>
      {!data.expanded &&
        Array.from({ length: Math.min(3, (data.stack ?? 1) - 1) }).map((_, i) => (
          <div
            key={i}
            className="absolute inset-0 rounded-lg border border-[#2e2e34] bg-[#232329]"
            style={{ transform: `translate(${(i + 1) * 7}px, ${(i + 1) * 7}px)`, zIndex: -1 }}
          />
        ))}
      <div
        className={`cursor-grab rounded-lg border p-3 shadow-float active:cursor-grabbing ${
          sec ? "border-[#f16a5f66] bg-[#26262b]" : "border-[#4a4a58] bg-[#26262b]"
        } ${data.selected ? "outline outline-2 outline-[#f16a5f]" : ""}`}
        style={sec ? { boxShadow: "0 0 34px rgba(241,106,95,0.16)" } : undefined}
      >
        <div className="flex items-start justify-between gap-2">
          <div className="flex min-w-0 items-start gap-1.5">
            <IconLayers size={13} className="mt-0.5 shrink-0 text-txt-faint" />
            <div className="min-w-0 text-[13px] font-semibold leading-snug text-txt-hi">{data.cardTitle}</div>
          </div>
          <LinesChip lines={data.lines} />
        </div>
        {data.sub ? <div className="mt-0.5 pl-5 text-[11px] text-txt-faint">{data.sub}</div> : null}
        {data.why ? <div className="mt-1 pl-5 text-[11px] leading-snug text-txt-lo">{data.why}</div> : null}
        <div className="mt-2 flex flex-wrap gap-1">
          {(data.tags ?? []).map((t) => (
            <span
              key={t}
              className={`rounded border px-1 py-px text-[10px] ${
                t === "MIXED" ? "border-purple-400/40 text-purple-300" : "border-ink-500 text-txt-lo"
              }`}
            >
              {t}
            </span>
          ))}
          {data.dependents != null && data.dependents > 0 && (
            <span className="rounded border border-ink-600 px-1 py-px text-[10px] text-txt-faint">
              {data.dependents} dependents
            </span>
          )}
          {data.risk >= 24 && (
            <span className="rounded border border-[#f16a5f40] bg-[#f16a5f14] px-1 py-px text-[10px] font-semibold text-[#f1998f]">
              RISK {Math.round(data.risk)}
            </span>
          )}
        </div>
        {sec ? <SecurityRow ids={data.security!} onPick={(fid) => data.onSelect(id)} /> : null}
        {(data.files?.length ?? 0) > 0 && (
          <div className="mt-2 border-t border-ink-600 pt-2">
            <button
              onClick={(e) => {
                e.stopPropagation();
                data.onToggleExpand(id);
              }}
              className="flex items-center gap-1 text-[11px] text-txt-lo hover:text-txt-hi"
            >
              <IconChevronDown size={12} className={data.expanded ? "" : "-rotate-90"} />
              {data.expanded ? "Hide files" : `Show ${data.files!.length} files`}
              {(data.stack ?? 1) > 1 && !data.expanded ? ` · ×${data.stack} stack` : ""}
            </button>
            {data.expanded && (
              <div className="mt-1.5 flex max-h-32 flex-col gap-1 overflow-y-auto">
                {data.files!.slice(0, 12).map((f) => (
                  <div key={f.path} className="flex items-center justify-between gap-2 font-mono text-[10px]">
                    <span className="truncate text-txt-mid" title={f.path}>
                      {f.path}
                    </span>
                    <span className="shrink-0 text-txt-faint">
                      +{f.added} −{f.deleted}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function FileCard({ data }: { data: FileNodeData }) {
  const impacted = data.impact === "impacted";
  const upstream = data.impact === "upstream";
  const downstream = data.impact === "downstream";
  return (
    <div
      className={`w-full cursor-grab rounded-md border p-2 active:cursor-grabbing ${
        impacted
          ? "border-[#f16a5f66] bg-[#2b1618]"
          : upstream
            ? "border-[#3fb97044] bg-[#1d2a22]"
            : downstream
              ? "border-[#60a5fa44] bg-[#16202e]"
              : "border-ink-500 bg-ink-750"
      } ${data.selected ? "outline outline-2 outline-[#f16a5f]" : ""}`}
      style={{ opacity: data.dimmed ? 0.32 : 1 }}
    >
      <div className="flex items-center justify-between gap-2">
        <span className="flex min-w-0 items-center gap-1.5">
          <IconFile size={12} className="shrink-0 opacity-70" />
          <span
            className={`truncate font-mono text-[12px] font-semibold ${
              impacted ? "text-[#f1998f]" : upstream ? "text-[#7ee2a8]" : downstream ? "text-[#93c5fd]" : "text-txt-hi"
            }`}
            title={data.filePath ?? data.cardTitle}
          >
            {data.cardTitle}
          </span>
        </span>
        <LinesChip lines={data.lines} />
      </div>
      {data.sub ? <div className="mt-0.5 truncate text-[11px] text-txt-faint">{data.sub}</div> : null}
      {data.why ? <div className="mt-0.5 line-clamp-2 text-[11px] text-txt-lo">{data.why}</div> : null}
      {data.impact ? (
        <span
          className={`mt-1 inline-block rounded border px-1 text-[9px] uppercase tracking-wider ${
            impacted
              ? "border-[#f16a5f40] text-[#f1998f]"
              : upstream
                ? "border-[#3fb97040] text-[#7ee2a8]"
                : "border-[#60a5fa40] text-[#93c5fd]"
          }`}
        >
          {data.impact === "impacted" ? "Potentially impacted" : data.impact}
        </span>
      ) : null}
    </div>
  );
}

function FlowNode(props: NodeProps<BlastFlowNode>) {
  const d = props.data;
  if (d.kind === "layer") return <LayerCard data={d} id={props.id} />;
  return <FileCard data={d} />;
}

const nodeTypes = { layer: FlowNode, file: FlowNode };

/**
 * Empty graph state: while the pipeline is still generating, show the live
 * pass timers instead of the "run the pipeline" dead end — the data is on
 * its way, not missing. Only when every pass settled do we say there is
 * genuinely no blast radius to map.
 */
function EmptyGraphState() {
  const entry = usePipeline();
  const generating =
    entry.status === "ready" &&
    (entry.snapshot.overall === "running" || entry.snapshot.overall === "pending");
  if (generating) {
    const active = entry.snapshot.passes.filter(
      (p) => p.status === "running" || p.status === "pending",
    );
    return (
      <div className="flex h-full items-center justify-center p-8">
        <div className="w-[460px] rounded-xl border border-ink-600 bg-[#1b1b1f] p-6 text-center shadow-float">
          <IconSpinner size={22} className="mx-auto text-acc-blue" />
          <div className="mt-2 text-[15px] font-semibold text-txt-hi">
            Mapping the blast radius…
          </div>
          <p className="mt-1.5 text-[13px] leading-relaxed text-txt-lo">
            The security and review passes are still running. The graph
            appears here when their findings land.
          </p>
          <div className="mx-auto mt-3 flex max-w-[320px] flex-col gap-1">
            {active.map((p) => {
              const elapsed =
                p.durationMs > 0
                  ? p.durationMs
                  : p.startedAt
                    ? Date.now() - new Date(p.startedAt).getTime()
                    : 0;
              return (
                <div key={p.name} className="flex items-center gap-1.5 text-2xs">
                  <Dot color={p.status === "running" ? "#60a5fa" : "#6b6b74"} />
                  <span className="truncate text-txt-mid">{p.title}</span>
                  <span className="ml-auto shrink-0 font-mono text-txt-faint">
                    {p.status === "running" ? formatDuration(elapsed) : "queued"}
                  </span>
                </div>
              );
            })}
          </div>
        </div>
      </div>
    );
  }
  return (
    <div className="flex h-full items-center justify-center p-8">
      <div className="w-[460px] rounded-xl border border-ink-600 bg-[#1b1b1f] p-6 text-center shadow-float">
        <IconShieldAlert size={22} className="mx-auto text-acc-orange" />
        <div className="mt-2 text-[15px] font-semibold text-txt-hi">No material blast radius</div>
        <p className="mt-1.5 text-[13px] leading-relaxed text-txt-lo">
          The available evidence did not establish a larger impact path beyond the changed ranges. Generate
          layer + findings JSON to map upstream, downstream, and potentially impacted components.
        </p>
        <code className="mt-3 block rounded-md border border-ink-600 bg-ink-850 px-2 py-1.5 font-mono text-[11px] text-txt-mid">
          letsreview layers &lt;repo&gt;
        </code>
      </div>
    </div>
  );
}

export function BlastRadiusPage() {
  const { projectID } = useRoute();
  const entry = useStack();
  const ready = entry.status === "ready";
  const stack = ready ? entry.stack : null;

  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [selectedEdgeId, setSelectedEdgeId] = useState<string | null>(null);
  const [findingsOpen, setFindingsOpen] = useState(true);
  const [securityMode, setSecurityMode] = useState(true);
  const [activeFinding, setActiveFinding] = useState<string | null>(null);
  const [showLabels, setShowLabels] = useState(true);
  const [tidy, setTidy] = useState(false);
  const [view, setView] = useState<"graph" | "list">("graph");
  const [query, setQuery] = useState("");
  const [kindFilter, setKindFilter] = useState<Set<string>>(
    () => new Set(["changed", "upstream", "downstream", "impacted"]),
  );
  const [expandedLayers, setExpandedLayers] = useState<Set<string>>(new Set());
  const [allExpanded, setAllExpanded] = useState(false);
  const [copied, setCopied] = useState<string | null>(null);

  const blastNodes: BlastNode[] = stack?.blastNodes ?? [];
  const blastEdges: BlastEdge[] = stack?.blastEdges ?? [];
  const blastStats = stack?.blastStats ?? [];
  const securityConcerns: SecurityConcern[] = stack?.securityConcerns ?? [];
  const layers: Layer[] = stack?.layers ?? [];

  const layerById = useMemo(() => {
    const m = new Map<number, Layer>();
    for (const l of layers) m.set(l.id, l);
    return m;
  }, [layers]);

  const nodeById = useMemo(() => {
    const m = new Map<string, BlastNode>();
    for (const n of blastNodes) m.set(n.id, n);
    return m;
  }, [blastNodes]);

  // Security highlight set: active finding path, or all security paths.
  const highlight = useMemo(() => {
    if (!securityMode) return null;
    const keep = new Set<string>();
    const edgeKeep = new Set<string>();
    const touched = (id: string) => {
      keep.add(id);
    };
    if (activeFinding) {
      for (const n of blastNodes) {
        if ((n.security ?? []).includes(activeFinding)) touched(n.id);
      }
      // 1-hop neighbours of the finding's nodes.
      const seeds = new Set(keep);
      blastEdges.forEach((e, i) => {
        if (seeds.has(e.from) || seeds.has(e.to)) {
          keep.add(e.from);
          keep.add(e.to);
          edgeKeep.add(`e${i}`);
        }
      });
      return { nodes: keep, edges: edgeKeep };
    }
    for (const n of blastNodes) {
      if ((n.security ?? []).length > 0) touched(n.id);
    }
    if (keep.size === 0) return null;
    const seeds = new Set(keep);
    blastEdges.forEach((e, i) => {
      if (seeds.has(e.from) || seeds.has(e.to)) {
        keep.add(e.from);
        keep.add(e.to);
        edgeKeep.add(`e${i}`);
      }
    });
    return { nodes: keep, edges: edgeKeep };
  }, [securityMode, activeFinding, blastNodes, blastEdges]);

  const q = query.trim().toLowerCase();
  const visibleNodes = useMemo(
    () =>
      blastNodes.filter((n) => {
        const kind = n.kind === "layer" ? "changed" : (n.impact ?? "changed");
        if (!kindFilter.has(kind)) return false;
        return true;
      }),
    [blastNodes, kindFilter],
  );
  const visibleIds = useMemo(() => new Set(visibleNodes.map((n) => n.id)), [visibleNodes]);

  const tidyMap = useMemo(() => (tidy ? tidyPositions(blastNodes) : null), [tidy, blastNodes]);

  const initialNodes = useMemo<Node<BlastFlowNode["data"]>[]>(
    () =>
      visibleNodes.map((n) => {
        const pos = tidyMap?.get(n.id) ?? { x: n.x, y: n.y };
        const dimmed =
          (highlight ? !highlight.nodes.has(n.id) : false) ||
          (q ? !(`${n.title} ${n.sub ?? ""} ${n.filePath ?? ""}`.toLowerCase().includes(q)) : false);
        const files =
          n.kind === "layer"
            ? (() => {
                const lid = n.layerId ?? (n.id.startsWith("n") ? Number(n.id.slice(1)) || undefined : undefined);
                const layer = lid != null ? layerById.get(lid) : undefined;
                return layer?.files.map((f) => ({ path: f.path, added: f.added, deleted: f.deleted }));
              })()
            : undefined;
        const expanded = allExpanded || expandedLayers.has(n.id);
        return {
          id: n.id,
          type: n.kind,
          position: pos,
          draggable: true,
          style: { width: n.kind === "layer" ? 250 : 200 },
          data: {
            kind: n.kind,
            cardTitle: n.title,
            sub: n.sub,
            lines: n.lines,
            tags: n.tags,
            dependents: n.dependents,
            security: n.security,
            stack: n.stack,
            impact: n.impact,
            filePath: n.filePath,
            layerId:
              n.layerId ?? (n.kind === "layer" && n.id.startsWith("n") ? Number(n.id.slice(1)) || undefined : undefined),
            why: n.why ?? (n.kind === "layer" && n.layerId ? layerById.get(n.layerId)?.description : undefined),
            files,
            expanded,
            dimmed,
            selected: n.id === selectedId,
            risk: riskScore(n),
            onSelect: (id: string) => handleSelectNode(id),
            onToggleExpand: (id: string) => toggleExpand(id),
          } as BlastFlowNode["data"],
        };
      }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [visibleNodes, tidyMap, highlight, q, selectedId, expandedLayers, allExpanded, layerById],
  );

  const initialEdges = useMemo<Edge[]>(
    () =>
      blastEdges
        .map((e, i) => ({ e, i }))
        .filter(({ e }) => visibleIds.has(e.from) && visibleIds.has(e.to))
        .map(({ e, i }) => {
          const id = `e${i}`;
          const dimmed = highlight ? !highlight.edges.has(id) : false;
          const selected = selectedEdgeId === id;
          return {
            id,
            source: e.from,
            target: e.to,
            type: "smoothstep",
            animated: e.kind === "impacted",
            style: {
              stroke: selected ? "#f16a5f" : (EDGE_COLOR[e.kind] ?? "#3fb97088"),
              strokeWidth: selected ? 3 : 2,
              opacity: dimmed ? 0.18 : 1,
            },
            markerEnd: {
              type: MarkerType.ArrowClosed,
              width: 16,
              height: 16,
              color: selected ? "#f16a5f" : (EDGE_COLOR[e.kind] ?? "#3fb97088"),
            },
            label: showLabels && e.label ? (e.badge ? `${e.label}  ·  ${e.badge}` : e.label) : undefined,
            labelStyle: { fill: selected ? "#f1998f" : "#9ca3af", fontSize: 11 },
            labelBgStyle: { fill: "#1b1b1f", fillOpacity: 0.95 },
            labelBgPadding: [6, 3] as [number, number],
            labelBgBorderRadius: 6,
          };
        }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [blastEdges, visibleIds, highlight, selectedEdgeId, showLabels],
  );

  const [nodes, setNodes, onNodesChange] = useNodesState<BlastFlowNode>(initialNodes);
  const [edges, setEdges, onEdgesChange] = useEdgesState<Edge>(initialEdges);

  // useNodesState captures the first mount only; resync when the stack,
  // filters, or highlight change so polling and toggles update the canvas.
  useEffect(() => {
    setNodes(initialNodes as BlastFlowNode[]);
  }, [initialNodes, setNodes]);
  useEffect(() => {
    setEdges(initialEdges);
  }, [initialEdges, setEdges]);

  useEffect(() => {
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        setSelectedId(null);
        setSelectedEdgeId(null);
        setActiveFinding(null);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  if (!ready || !stack) {
    if (entry.status === "error") {
      return (
        <div className="flex h-full items-center justify-center text-sm text-txt-faint">
          Could not load the blast radius — is the letsreview server running?
        </div>
      );
    }
    return (
      <div className="flex h-full items-center justify-center text-sm text-txt-faint">Loading blast radius…</div>
    );
  }

  function handleSelectNode(id: string) {
    setSelectedId((cur) => (cur === id ? null : id));
    setSelectedEdgeId(null);
  }
  function toggleExpand(id: string) {
    setExpandedLayers((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  }
  function toggleAllExpanded() {
    setAllExpanded((v) => {
      if (!v) {
        setExpandedLayers(new Set(blastNodes.filter((n) => n.kind === "layer").map((n) => n.id)));
      } else {
        setExpandedLayers(new Set());
      }
      return !v;
    });
  }
  function toggleKind(kind: string) {
    setKindFilter((prev) => {
      const next = new Set(prev);
      if (next.has(kind)) next.delete(kind);
      else next.add(kind);
      return next;
    });
  }
  function focusFinding(id: string | null) {
    setActiveFinding((cur) => (cur === id ? null : id));
    if (id) setSecurityMode(true);
  }
  function copyText(text: string, key: string) {
    void navigator.clipboard?.writeText(text).then(
      () => {
        setCopied(key);
        window.setTimeout(() => setCopied((c) => (c === key ? null : c)), 1200);
      },
      () => {},
    );
  }
  function openLayer(layerId?: number) {
    if (layerId == null) return;
    navigate(routeToHash({ name: "layer", layerId, projectID }));
  }

  const selectedNode = selectedId ? nodeById.get(selectedId) ?? null : null;
  const selectedEdgeIdx = selectedEdgeId ? Number(selectedEdgeId.slice(1)) : null;
  const selectedEdge = selectedEdgeIdx != null && !Number.isNaN(selectedEdgeIdx) ? blastEdges[selectedEdgeIdx] : null;
  const selectedFinding = activeFinding ? securityConcerns.find((c) => c.id === activeFinding) ?? null : null;
  const selectedNodeConcerns = (selectedNode?.security ?? [])
    .map((id) => securityConcerns.find((c) => c.id === id))
    .filter((c): c is SecurityConcern => Boolean(c));
  const selectedLayer = selectedNode?.kind === "layer" ? layerById.get(selectedNode.layerId ?? -1) ?? null : null;
  const risk = overallRisk(securityConcerns, blastNodes);

  const ranked = [...blastNodes].sort((a, b) => riskScore(b) - riskScore(a));

  const handleInit = (inst: {
    fitView: (o?: object) => Promise<boolean>;
    getViewport: () => { x: number; y: number; zoom: number };
    setViewport: (v: { x: number; y: number; zoom: number }) => Promise<boolean>;
  }) => {
    void inst.fitView({ padding: 0.2 }).then(() => {
      const v = inst.getViewport();
      void inst.setViewport({ ...v, x: v.x + 260 });
    });
  };

  return (
    <div className="relative flex h-full w-full overflow-hidden bg-[#161618]">
      {/* graph / list */}
      <div className="absolute inset-0">
        {view === "graph" ? (
          blastNodes.length === 0 ? (
            <EmptyGraphState />
          ) : (
            <ReactFlowProvider>
              <ReactFlow
                nodes={nodes}
                edges={edges}
                onNodesChange={onNodesChange}
                onEdgesChange={onEdgesChange}
                nodeTypes={nodeTypes}
                onNodeClick={(_, node) => {
                  handleSelectNode(node.id);
                }}
                onEdgeClick={(_, edge) => {
                  setSelectedEdgeId(edge.id);
                  setSelectedId(null);
                }}
                onPaneClick={() => {
                  setSelectedId(null);
                  setSelectedEdgeId(null);
                }}
                onInit={handleInit}
                fitView
                fitViewOptions={{ padding: 0.25 }}
                minZoom={0.25}
                maxZoom={2}
                proOptions={{ hideAttribution: true }}
              >
                <Background variant={BackgroundVariant.Dots} gap={24} size={1} color="#26262b" />
                <Controls position="bottom-left" showInteractive={false} />
                <MiniMap
                  pannable
                  zoomable
                  className="!border !border-ink-600 !bg-[#1b1b1f]"
                  maskColor="rgba(22,22,24,0.7)"
                />
              </ReactFlow>
            </ReactFlowProvider>
          )
        ) : (
          <div className="h-full overflow-y-auto p-6 pl-[480px] pr-[380px]">
            <div className="overflow-hidden rounded-xl border border-ink-600 bg-[#1b1b1f]">
              <div className="flex items-center justify-between border-b border-ink-700 px-4 py-2.5">
                <span className="text-sm font-medium text-txt-hi">Components by risk</span>
                <span className="text-2xs text-txt-faint">{ranked.length} nodes · sorted by impact score</span>
              </div>
              {ranked.map((n) => {
                const score = riskScore(n);
                const max = Math.max(1, riskScore(ranked[0]));
                return (
                  <button
                    key={n.id}
                    onClick={() => {
                      handleSelectNode(n.id);
                      setView("graph");
                    }}
                    className={`flex w-full items-center gap-3 border-b border-ink-700 px-4 py-2.5 text-left last:border-0 hover:bg-ink-800 ${
                      selectedId === n.id ? "bg-ink-800" : ""
                    }`}
                  >
                    <Dot
                      color={
                        n.impact === "impacted"
                          ? "#f16a5f"
                          : n.impact === "downstream"
                            ? "#60a5fa"
                            : n.impact === "upstream"
                              ? "#3fb970"
                              : "#8b8b94"
                      }
                      label={n.impact}
                    />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-[13px] text-txt-hi">{n.title}</span>
                      <span className="block truncate text-2xs text-txt-faint">
                        {n.kind} · {IMPACT_LABEL[n.impact ?? "changed"] ?? n.impact} · {n.lines ?? 0} lines
                        {(n.security?.length ?? 0) > 0 ? ` · ${(n.security ?? []).join(", ")}` : ""}
                      </span>
                      <span className="mt-1 block h-1 overflow-hidden rounded bg-ink-700">
                        <span className="block h-full rounded bg-crit/80" style={{ width: `${(score / max) * 100}%` }} />
                      </span>
                    </span>
                    <span className="font-mono text-2xs text-txt-lo">{Math.round(score)}</span>
                  </button>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {/* header card */}
      <div className="absolute left-8 top-6 z-20 w-fit max-w-[560px] rounded-xl border border-ink-600 bg-[#1b1b1f]/95 p-4 shadow-float">
        <div className="flex flex-wrap items-center gap-2">
          <IconShieldAlert size={16} className="text-acc-orange" />
          <span className="text-[15px] font-semibold text-txt-hi">Security blast radius</span>
          <Chip tone={risk.tone === "green" ? "green" : risk.tone === "yellow" ? "yellow" : risk.tone}>{risk.label}</Chip>
          <span className="h-5 w-px bg-ink-600" />
          <button
            onClick={toggleAllExpanded}
            className="flex h-8 items-center gap-1.5 rounded-md border border-ink-500 px-2.5 text-sm text-txt-mid hover:bg-ink-700"
            title={allExpanded ? "Collapse grouped components" : "Expand grouped components"}
          >
            {allExpanded ? <IconCollapse size={13} /> : <IconExpand size={13} />}
            {allExpanded ? "Collapse all" : "Expand all"}
          </button>
          <button
            onClick={() => setSecurityMode((v) => !v)}
            className={`flex h-8 items-center gap-2 rounded-md border px-2.5 text-sm hover:bg-ink-700 ${
              securityMode ? "border-[#f16a5f66] text-[#f1998f]" : "border-ink-500 text-txt-mid"
            }`}
            title="Highlight components and paths tied to security findings"
          >
            <IconShield size={13} /> Security · {securityConcerns.length}
            {securityConcerns.some((c) => c.severity === "High" || c.severity === "Critical") ? (
              <Chip tone="red">{securityConcerns.some((c) => c.severity === "Critical") ? "CRITICAL" : "HIGH"}</Chip>
            ) : null}
          </button>
          <div className="flex h-8 overflow-hidden rounded-md border border-ink-500 text-sm">
            {(["graph", "list"] as const).map((v) => (
              <button
                key={v}
                onClick={() => setView(v)}
                className={`px-2.5 capitalize ${view === v ? "bg-ink-700 text-txt-hi" : "text-txt-lo hover:bg-ink-800"}`}
              >
                {v}
              </button>
            ))}
          </div>
        </div>
        <div className="mt-2 flex flex-wrap gap-2 text-xs text-txt-lo">
          {blastStats.map((s, i) => (
            <span key={s.label} className={i > 0 ? "border-l border-ink-600 pl-2" : ""}>
              <span className={s.label === "Potentially Impacted" ? "text-crit" : ""}>{s.count}</span> {s.label}
            </span>
          ))}
        </div>
        <div className="mt-2.5 flex flex-wrap items-center gap-1.5">
          {(["changed", "upstream", "downstream", "impacted"] as const).map((k) => {
            const on = kindFilter.has(k);
            return (
              <button
                key={k}
                onClick={() => toggleKind(k)}
                className={`flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-2xs ${
                  on ? "border-ink-500 bg-ink-700 text-txt-hi" : "border-ink-600 text-txt-faint opacity-60"
                }`}
              >
                <Dot
                  color={EDGE_COLOR[k]?.slice(0, 7) ?? "#8b8b94"}
                  label={IMPACT_LABEL[k]}
                />
                {IMPACT_LABEL[k]}
              </button>
            );
          })}
          <button
            onClick={() => setShowLabels((v) => !v)}
            className={`rounded-full border px-2 py-0.5 text-2xs ${
              showLabels ? "border-ink-500 bg-ink-700 text-txt-hi" : "border-ink-600 text-txt-faint"
            }`}
          >
            Labels {showLabels ? "on" : "off"}
          </button>
          <button
            onClick={() => setTidy((v) => !v)}
            className={`rounded-full border px-2 py-0.5 text-2xs ${
              tidy ? "border-acc-blue/50 bg-acc-blue/10 text-acc-blue" : "border-ink-600 text-txt-faint"
            }`}
            title="Column layout: upstream → changed → downstream → impacted"
          >
            Tidy layout {tidy ? "on" : "off"}
          </button>
        </div>
        <div className="mt-2 flex items-center gap-1.5 rounded-md border border-ink-600 bg-ink-850 px-2 py-1.5">
          <IconSearch size={13} className="shrink-0 text-txt-faint" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter components…"
            className="w-full bg-transparent text-[13px] text-txt-hi outline-none placeholder:text-txt-faint"
          />
          {query ? (
            <button onClick={() => setQuery("")} className="text-txt-faint hover:text-txt-hi">
              <IconX size={13} />
            </button>
          ) : null}
        </div>
      </div>

      {/* findings panel */}
      <div className="absolute left-8 top-[268px] z-20 flex max-h-[calc(100%-300px)] w-[430px] flex-col overflow-hidden rounded-xl border border-ink-600 bg-[#1b1b1f]/95 shadow-float">
        <button onClick={() => setFindingsOpen((o) => !o)} className="flex w-full items-center gap-2 px-4 py-3 text-left">
          <IconShield size={14} className="text-acc-orange" />
          <span className="text-sm font-medium text-txt-hi">Security findings</span>
          <Chip tone="neutral">{securityConcerns.length}</Chip>
          {activeFinding ? (
            <span className="rounded border border-[#f16a5f40] px-1.5 font-mono text-2xs text-[#f1998f]">
              {activeFinding}
            </span>
          ) : null}
          <IconChevronDown
            size={14}
            className={`ml-auto text-txt-faint transition-transform ${findingsOpen ? "" : "-rotate-90"}`}
          />
        </button>
        {findingsOpen && (
          <>
            {securityConcerns.length === 0 ? (
              <div className="border-t border-ink-700 px-4 py-3">
                <PipelineBanner passName="security" what="Security analysis" />
                <p className="mt-2 text-[13px] text-txt-lo">
                  Changed code structure — no security findings matched this graph. The map still shows how changed
                  components connect to upstream and downstream code.
                </p>
              </div>
            ) : (
              <div className="max-h-[380px] divide-y divide-ink-700 overflow-y-auto border-t border-ink-700">
                <button
                  onClick={() => focusFinding(null)}
                  className={`flex w-full items-center gap-2 px-4 py-2 text-left text-2xs ${
                    activeFinding === null && securityMode ? "bg-ink-800 text-txt-hi" : "text-txt-faint hover:bg-ink-850"
                  }`}
                >
                  <IconCheck size={12} />
                  {securityMode && !activeFinding ? "Highlighting all security paths" : "Highlight all security paths"}
                </button>
                {securityConcerns.map((c) => {
                  const active = activeFinding === c.id;
                  return (
                    <button
                      key={c.id}
                      onClick={() => focusFinding(c.id)}
                      className={`block w-full px-4 py-3 text-left hover:bg-ink-850 ${active ? "bg-ink-800" : ""}`}
                    >
                      <div className="flex items-center gap-2">
                        <span
                          className={`rounded border px-1.5 font-mono text-2xs ${
                            active
                              ? "border-[#f16a5f] text-[#f1998f]"
                              : "border-purple-400/40 text-purple-300"
                          }`}
                        >
                          {c.id}
                        </span>
                        <Chip tone="red">{c.severity.toUpperCase()}</Chip>
                        <span className="text-2xs text-txt-faint">
                          {Math.max(1, c.files.length)} component{c.files.length > 1 ? "s" : ""}
                        </span>
                        {active ? <IconCheck size={12} className="ml-auto text-[#f1998f]" /> : null}
                      </div>
                      <div className="mt-1 text-[13px] font-medium leading-snug text-txt-hi">{c.title}</div>
                      <p className="mt-1 text-[13px] leading-relaxed text-txt-mid">{c.detail}</p>
                    </button>
                  );
                })}
              </div>
            )}
            <div className="border-t border-ink-700 px-4 py-2 text-2xs text-txt-faint">
              {selectedFinding
                ? `Focusing ${selectedFinding.id} — unrelated paths dimmed`
                : selectedNode
                  ? `${selectedNode.id} selected — see inspector →`
                  : "Select a highlighted component to inspect evidence"}
            </div>
          </>
        )}
      </div>

      {/* inspector */}
      <div className="absolute bottom-6 right-6 top-6 z-20 flex w-[340px] flex-col overflow-hidden rounded-xl border border-ink-600 bg-[#1b1b1f]/95 shadow-float">
        <div className="flex items-center justify-between border-b border-ink-700 px-4 py-2.5">
          <span className="text-sm font-medium text-txt-hi">Inspector</span>
          {(selectedId || selectedEdgeId || activeFinding) && (
            <button
              onClick={() => {
                setSelectedId(null);
                setSelectedEdgeId(null);
                setActiveFinding(null);
              }}
              className="flex items-center gap-1 text-2xs text-txt-faint hover:text-txt-hi"
            >
              <IconX size={12} /> Clear
            </button>
          )}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto">
          {selectedEdge && selectedEdgeIdx != null ? (
            <div className="px-4 py-3">
              <div className="text-2xs uppercase tracking-wider text-txt-faint">Relationship</div>
              <div className="mt-1 text-[13px] font-semibold text-txt-hi">
                {nodeById.get(selectedEdge.from)?.title ?? selectedEdge.from} →{" "}
                {nodeById.get(selectedEdge.to)?.title ?? selectedEdge.to}
              </div>
              <div className="mt-2 flex flex-wrap gap-1">
                <Chip tone={selectedEdge.kind === "impacted" ? "red" : selectedEdge.kind === "downstream" ? "blue" : "green"}>
                  {selectedEdge.kind.toUpperCase()}
                </Chip>
                {selectedEdge.badge ? <Chip tone="neutral">{selectedEdge.badge}</Chip> : null}
                {selectedEdge.confidence ? <Chip tone="neutral">{selectedEdge.confidence} confidence</Chip> : null}
              </div>
              {selectedEdge.label ? (
                <p className="mt-2 text-[13px] leading-relaxed text-txt-mid">{selectedEdge.label}</p>
              ) : null}
              {selectedEdge.detail ? (
                <p className="mt-1 text-[12px] leading-relaxed text-txt-lo">{selectedEdge.detail}</p>
              ) : (
                <p className="mt-1 text-[12px] text-txt-faint">
                  Evidence-backed connection for this review — it does not by itself mean a defect.
                </p>
              )}
              <div className="mt-3 flex flex-wrap gap-1.5">
                <button
                  onClick={() => selectedEdge && handleSelectNode(selectedEdge.from)}
                  className="rounded-md border border-ink-500 px-2 py-1 text-2xs text-txt-mid hover:bg-ink-700"
                >
                  Inspect source
                </button>
                <button
                  onClick={() => selectedEdge && handleSelectNode(selectedEdge.to)}
                  className="rounded-md border border-ink-500 px-2 py-1 text-2xs text-txt-mid hover:bg-ink-700"
                >
                  Inspect target
                </button>
              </div>
            </div>
          ) : selectedNode ? (
            <div className="px-4 py-3">
              <div className="flex items-center gap-1.5 text-2xs uppercase tracking-wider text-txt-faint">
                {selectedNode.kind === "layer" ? <IconLayers size={12} /> : <IconFile size={12} />}
                {selectedNode.kind} · {IMPACT_LABEL[selectedNode.impact ?? "changed"] ?? selectedNode.impact}
              </div>
              <div className="mt-1 text-[14px] font-semibold leading-snug text-txt-hi">{selectedNode.title}</div>
              {selectedNode.sub ? <div className="mt-0.5 text-[12px] text-txt-faint">{selectedNode.sub}</div> : null}
              {(selectedNode.why ?? selectedLayer?.description) ? (
                <p className="mt-2 text-[13px] leading-relaxed text-txt-mid">
                  {selectedNode.why ?? selectedLayer?.description}
                </p>
              ) : null}
              <div className="mt-2.5 grid grid-cols-3 gap-1.5 text-center">
                <div className="rounded-md border border-ink-600 bg-ink-850 px-1 py-1.5">
                  <div className="font-mono text-sm text-txt-hi">{selectedNode.lines ?? 0}</div>
                  <div className="text-2xs text-txt-faint">lines</div>
                </div>
                <div className="rounded-md border border-ink-600 bg-ink-850 px-1 py-1.5">
                  <div className="font-mono text-sm text-txt-hi">{selectedNode.dependents ?? 0}</div>
                  <div className="text-2xs text-txt-faint">dependents</div>
                </div>
                <div className="rounded-md border border-ink-600 bg-ink-850 px-1 py-1.5">
                  <div className="font-mono text-sm text-txt-hi">{Math.round(riskScore(selectedNode))}</div>
                  <div className="text-2xs text-txt-faint">impact</div>
                </div>
              </div>
              {selectedNodeConcerns.length > 0 && (
                <div className="mt-3">
                  <div className="text-2xs font-semibold uppercase tracking-wider text-txt-faint">
                    Linked findings
                  </div>
                  <div className="mt-1.5 flex flex-col gap-1.5">
                    {selectedNodeConcerns.map((c) => (
                      <button
                        key={c.id}
                        onClick={() => focusFinding(c.id)}
                        className={`rounded-md border p-2 text-left ${
                          activeFinding === c.id
                            ? "border-[#f16a5f66] bg-[#f16a5f0d]"
                            : "border-ink-600 bg-ink-850 hover:border-ink-500"
                        }`}
                      >
                        <div className="flex items-center gap-1.5">
                          <span className="font-mono text-2xs text-purple-300">{c.id}</span>
                          <Chip tone="red">{c.severity.toUpperCase()}</Chip>
                        </div>
                        <div className="mt-1 text-[12px] font-medium text-txt-hi">{c.title}</div>
                      </button>
                    ))}
                  </div>
                </div>
              )}
              <div className="mt-3">
                <div className="text-2xs font-semibold uppercase tracking-wider text-txt-faint">Evidence</div>
                <div className="mt-1.5 flex flex-col gap-1">
                  {(selectedLayer?.files.map((f) => f.path) ?? (selectedNode.filePath ? [selectedNode.filePath] : [])).slice(0, 8).map((p) => (
                    <div
                      key={p}
                      className="flex items-center justify-between gap-2 rounded border border-ink-600 bg-ink-850 px-2 py-1"
                    >
                      <span className="truncate font-mono text-[11px] text-txt-mid" title={p}>
                        {p}
                      </span>
                      <button
                        onClick={() => copyText(p, p)}
                        className="shrink-0 text-txt-faint hover:text-txt-hi"
                        title="Copy path"
                      >
                        {copied === p ? <IconCheck size={12} /> : <IconCopy size={12} />}
                      </button>
                    </div>
                  ))}
                  {blastEdges
                    .filter((e) => e.from === selectedNode.id || e.to === selectedNode.id)
                    .slice(0, 5)
                    .map((e, i) => (
                      <div key={`${e.from}-${e.to}-${i}`} className="rounded border border-ink-600 bg-ink-850 px-2 py-1.5">
                        <div className="font-mono text-[10px] text-txt-faint">
                          {e.from} → {e.to} · {e.kind}
                        </div>
                        {e.label ? <div className="mt-0.5 text-[11px] text-txt-lo">{e.label}</div> : null}
                      </div>
                    ))}
                </div>
              </div>
              <div className="mt-3 flex flex-wrap gap-1.5">
                {(selectedNode.layerId ?? selectedLayer?.id) != null && (
                  <button
                    onClick={() => openLayer(selectedNode.layerId ?? selectedLayer?.id)}
                    className="flex items-center gap-1 rounded-md border border-acc-green/50 px-2.5 py-1.5 text-2xs font-medium text-acc-green hover:bg-acc-green/10"
                  >
                    Open in layer <IconArrowUpRight size={12} />
                  </button>
                )}
                {(selectedNode.security?.length ?? 0) > 0 && (
                  <button
                    onClick={() => focusFinding(selectedNode.security![0])}
                    className="rounded-md border border-ink-500 px-2.5 py-1.5 text-2xs text-txt-mid hover:bg-ink-700"
                  >
                    Focus security path
                  </button>
                )}
              </div>
            </div>
          ) : selectedFinding ? (
            <div className="px-4 py-3">
              <div className="text-2xs uppercase tracking-wider text-txt-faint">Security finding</div>
              <div className="mt-1 flex items-center gap-1.5">
                <span className="rounded border border-purple-400/40 px-1.5 font-mono text-2xs text-purple-300">
                  {selectedFinding.id}
                </span>
                <Chip tone="red">{selectedFinding.severity.toUpperCase()}</Chip>
              </div>
              <div className="mt-1.5 text-[14px] font-semibold text-txt-hi">{selectedFinding.title}</div>
              <p className="mt-1 text-[13px] leading-relaxed text-txt-mid">{selectedFinding.detail}</p>
              <div className="mt-2 text-2xs text-txt-faint">
                {selectedFinding.files.join(" · ")}
                {selectedFinding.extra ? ` ${selectedFinding.extra}` : ""}
              </div>
              <button
                onClick={() => openLayer(selectedFinding.layerId)}
                className="mt-3 flex items-center gap-1 rounded-md border border-acc-green/50 px-2.5 py-1.5 text-2xs font-medium text-acc-green hover:bg-acc-green/10"
              >
                Open in layer {selectedFinding.layerId} <IconArrowUpRight size={12} />
              </button>
            </div>
          ) : (
            <div className="px-4 py-6 text-center">
              <IconShield size={20} className="mx-auto text-txt-faint" />
              <div className="mt-2 text-[13px] font-medium text-txt-hi">Select a component or relationship</div>
              <p className="mt-1 text-[12px] leading-relaxed text-txt-lo">
                Click a card to see why it matters, its evidence, and a shortcut back to the diff. Click an arrow to
                inspect the relationship type and confidence.
              </p>
              <div className="mt-3 rounded-md border border-ink-600 bg-ink-850 p-2 text-left text-[11px] text-txt-faint">
                Legend — <span className="text-[#7ee2a8]">green upstream</span> ·{" "}
                <span className="text-txt-hi">gray changed</span> · <span className="text-[#93c5fd]">blue downstream</span>{" "}
                · <span className="text-[#f1998f]">red potentially impacted</span>
              </div>
            </div>
          )}
        </div>
        <div className="border-t border-ink-700 px-4 py-2 text-2xs text-txt-faint">
          {selectedNode?.security?.length
            ? `Evidence: ${selectedNode.security.join(" · ")}`
            : "A connection means evidence was found — not proof of a defect."}
        </div>
      </div>
    </div>
  );
}
