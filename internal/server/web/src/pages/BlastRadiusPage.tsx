import { useMemo, useState } from "react";
import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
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
import { useStack } from "../lib/api";
import type { BlastEdge, BlastNode, SecurityConcern } from "../types";
import { IconChevronDown, IconExpand, IconShield, IconShieldAlert } from "../ui/icons";
import { Chip } from "../ui/kit";

const EDGE_COLOR: Record<string, string> = {
  changed: "#3fb970bb",
  upstream: "#3fb97077",
  downstream: "#60a5fa88",
  impacted: "#f16a5f99",
};

// ---------------- custom node data ----------------
type LayerNodeData = {
  kind: "layer";
  cardTitle: string;
  sub?: string;
  lines?: number;
  tags?: string[];
  dependents?: number;
  security?: string[];
  stack?: number;
  selected: boolean;
  onSelect: (id: string) => void;
};
type FileNodeData = {
  kind: "file";
  cardTitle: string;
  sub?: string;
  lines?: number;
  impact?: string;
  selected: boolean;
  onSelect: (id: string) => void;
};
type BlastFlowNode = Node<LayerNodeData | FileNodeData>;

function LinesChip({ lines }: { lines?: number }) {
  if (lines == null) return null;
  return (
    <span className="shrink-0 rounded border border-ink-500 bg-ink-750 px-1 font-mono text-[10px] text-txt-lo">
      {lines} ▤
    </span>
  );
}

function SecurityRow({ ids }: { ids: string[] }) {
  return (
    <div className="mt-1.5 flex flex-wrap items-center gap-1">
      <span className="inline-flex items-center gap-0.5 rounded border border-[#f16a5f40] bg-[#f16a5f14] px-1 py-px text-[10px] text-[#f1998f]">
        <IconShield size={10} className="shrink-0" /> Security
      </span>
      {ids.map((f) => (
        <span key={f} className="rounded border border-[#f16a5f40] px-1 py-px font-mono text-[10px] text-[#f1998f]">
          {f}
        </span>
      ))}
    </div>
  );
}

function LayerCard({ data }: { data: LayerNodeData }) {
  const sec = data.security && data.security.length > 0;
  return (
    <div className="relative w-full">
      {Array.from({ length: (data.stack ?? 1) - 1 }).map((_, i) => (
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
          <div className="text-[13px] font-semibold leading-snug text-txt-hi">{data.cardTitle}</div>
          <LinesChip lines={data.lines} />
        </div>
        {data.sub ? <div className="mt-0.5 text-[11px] text-txt-faint">{data.sub}</div> : null}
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
          {data.dependents != null && (
            <span className="rounded border border-ink-600 px-1 py-px text-[10px] text-txt-faint">
              {data.dependents} dependents
            </span>
          )}
        </div>
        {sec ? <SecurityRow ids={data.security!} /> : null}
      </div>
    </div>
  );
}

function FileCard({ data }: { data: FileNodeData }) {
  const impacted = data.impact === "impacted";
  const upstream = data.impact === "upstream";
  return (
    <div
      className={`w-full cursor-grab rounded-md border p-2 active:cursor-grabbing ${
        impacted
          ? "border-[#f16a5f66] bg-[#2b1618]"
          : upstream
            ? "border-[#3fb97044] bg-[#1d2a22]"
            : "border-ink-500 bg-ink-750"
      } ${data.selected ? "outline outline-2 outline-[#f16a5f]" : ""}`}
    >
      <div className="flex items-center justify-between gap-2">
        <span
          className={`font-mono text-[13px] font-semibold ${
            impacted ? "text-[#f1998f]" : upstream ? "text-[#7ee2a8]" : "text-txt-hi"
          }`}
        >
          {data.cardTitle}
        </span>
        <LinesChip lines={data.lines} />
      </div>
      {data.sub ? <div className="text-[11px] text-txt-faint">{data.sub}</div> : null}
      {data.impact ? (
        <span
          className={`mt-1 inline-block rounded border px-1 text-[9px] uppercase tracking-wider ${
            impacted ? "border-[#f16a5f40] text-[#f1998f]" : "border-[#3fb97040] text-[#7ee2a8]"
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
  const onSelect = () => d.onSelect(props.id);
  return (
    <div className="relative" style={{ width: "100%" }}>
      <Handle type="target" position={Position.Left} className="!h-1.5 !w-1.5 !border-none !bg-ink-500" />
      {d.kind === "layer" ? <LayerCard data={d} /> : <FileCard data={d} />}
      <Handle type="source" position={Position.Right} className="!h-1.5 !w-1.5 !border-none !bg-ink-500" />
    </div>
  );
}

const nodeTypes = { layer: FlowNode, file: FlowNode };

// ---------------- page ----------------
export function BlastRadiusPage() {
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [findingsOpen, setFindingsOpen] = useState(true);
  const entry = useStack();
  const ready = entry.status === "ready";
  const blastNodes: BlastNode[] = ready ? entry.stack.blastNodes : [];
  const blastEdges: BlastEdge[] = ready ? entry.stack.blastEdges : [];
  const blastStats = ready ? entry.stack.blastStats : [];
  const securityConcerns: SecurityConcern[] = ready ? entry.stack.securityConcerns : [];

  const initialNodes = useMemo<Node<BlastFlowNode["data"]>[]>(
    () =>
      blastNodes.map((n) => ({
        id: n.id,
        type: n.kind,
        position: { x: n.x, y: n.y },
        draggable: true,
        style: { width: n.kind === "layer" ? 230 : 180 },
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
          selected: false,
          onSelect: (id: string) => setSelectedId((cur) => (cur === id ? null : id)),
        },
      })),
    // Nodes are rebuilt only when the underlying stack changes; selection is
    // reflected separately via markSelected.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [entry],
  );

  const initialEdges = useMemo<Edge[]>(
    () =>
      blastEdges.map((e, i) => ({
        id: `e${i}`,
        source: e.from,
        target: e.to,
        type: "default",
        style: { stroke: EDGE_COLOR[e.kind] ?? "#3fb97088", strokeWidth: 2 },
        markerEnd: { type: MarkerType.ArrowClosed, width: 16, height: 16, color: EDGE_COLOR[e.kind] ?? "#3fb97088" },
        label: e.label ? (e.badge ? `${e.label}  ·  ${e.badge}` : e.label) : undefined,
        labelStyle: { fill: "#9ca3af", fontSize: 11 },
        labelBgStyle: { fill: "#1b1b1f", fillOpacity: 0.95 },
        labelBgPadding: [6, 3] as [number, number],
        labelBgBorderRadius: 6,
      })),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [entry],
  );

  const [nodes, setNodes, onNodesChange] = useNodesState<BlastFlowNode>(initialNodes);
  const [edges, , onEdgesChange] = useEdgesState<Edge>(initialEdges);
  // after fitView, pan right so the header/panel overlays don't cover the graph
  const handleInit = (inst: { fitView: (o?: object) => Promise<boolean>; getViewport: () => { x: number; y: number; zoom: number }; setViewport: (v: { x: number; y: number; zoom: number }) => Promise<boolean> }) => {
    void inst.fitView({ padding: 0.2 }).then(() => {
      const v = inst.getViewport();
      void inst.setViewport({ ...v, x: v.x + 250 });
    });
  };

  const selectedNode = selectedId ? nodes.find((n) => n.id === selectedId) : null;
  const selectedSecurity =
    selectedNode && selectedNode.data.kind === "layer" ? selectedNode.data.security : undefined;
  const selectedFinding =
    selectedSecurity && selectedSecurity.length
      ? securityConcerns.find((c) => c.id === selectedSecurity[0])
      : null;

  // reflect selection in node ring styling
  const markSelected = (id: string | null) => {
    setNodes((ns) => ns.map((n) => ({ ...n, data: { ...n.data, selected: n.id === id } })));
  };
  const handleSelect = (id: string) => {
    const next = selectedId === id ? null : id;
    setSelectedId(next);
    markSelected(next);
  };

  // The flow state hooks above capture initialNodes on first mount, so the
  // graph must not mount until the stack has loaded.
  if (!ready) {
    return (
      <div className="flex h-full items-center justify-center text-sm text-txt-faint">
        Loading blast radius…
      </div>
    );
  }

  return (
    <div className="relative h-full w-full overflow-hidden bg-[#161618]">
      <div className="absolute inset-0">
        <ReactFlowProvider>
          <ReactFlow
            nodes={nodes}
            edges={edges}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            nodeTypes={nodeTypes}
            onNodeClick={(_, node) => handleSelect(node.id)}
            onPaneClick={() => {
              setSelectedId(null);
              markSelected(null);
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
          </ReactFlow>
        </ReactFlowProvider>
      </div>

      {/* header card */}
      <div className="absolute left-8 top-6 z-20 w-fit rounded-xl border border-ink-600 bg-[#1b1b1f]/95 p-4 shadow-float">
        <div className="flex items-center gap-3">
          <IconShieldAlert size={16} className="text-acc-orange" />
          <span className="text-[15px] font-semibold text-txt-hi">Security blast radius</span>
          <span className="h-5 w-px bg-ink-600" />
          <button className="flex h-8 items-center gap-1.5 rounded-md border border-ink-500 px-2.5 text-sm text-txt-mid hover:bg-ink-700">
            <IconExpand size={13} /> Expand all
          </button>
          <button className="flex h-8 items-center gap-2 rounded-md border border-ink-500 px-2.5 text-sm text-txt-mid hover:bg-ink-700">
            <IconShield size={13} className="text-txt-mid" /> Security ·{" "}
            {securityConcerns.length}
            {securityConcerns.some((c) => c.severity === "High" || c.severity === "Critical") ? (
              <Chip tone="red">
                {securityConcerns.some((c) => c.severity === "Critical") ? "CRITICAL" : "HIGH"}
              </Chip>
            ) : null}
          </button>
        </div>
        <div className="mt-2 flex gap-2 text-xs text-txt-lo">
          {blastStats.map((s, i) => (
            <span key={s.label} className={i > 0 ? "border-l border-ink-600 pl-2" : ""}>
              <span className={s.label === "Potentially Impacted" ? "text-crit" : ""}>{s.count}</span> {s.label}
            </span>
          ))}
        </div>
      </div>

      {/* findings accordion */}
      <div className="absolute left-8 top-[118px] z-20 w-[430px] overflow-hidden rounded-xl border border-ink-600 bg-[#1b1b1f]/95 shadow-float">
        <button
          onClick={() => setFindingsOpen((o) => !o)}
          className="flex w-full items-center gap-2 px-4 py-3 text-left"
        >
          <IconShield size={14} className="text-acc-orange" />
          <span className="text-sm font-medium text-txt-hi">Security findings</span>
          <Chip tone="neutral">{securityConcerns.length}</Chip>
          <IconChevronDown
            size={14}
            className={`ml-auto text-txt-faint transition-transform ${findingsOpen ? "" : "-rotate-90"}`}
          />
        </button>
        {findingsOpen && (
          <>
            <div className="max-h-[420px] divide-y divide-ink-700 overflow-y-auto">
              {securityConcerns.map((c) => (
                <div key={c.id} className="px-4 py-3">
                  <div className="flex items-center gap-2">
                    <span className="rounded border border-purple-400/40 px-1.5 font-mono text-2xs text-purple-300">
                      {c.id}
                    </span>
                    <Chip tone="red">{c.severity.toUpperCase()}</Chip>
                    <span className="text-2xs text-txt-faint">
                      {Math.max(1, c.files.length)} component{c.files.length > 1 ? "s" : ""}
                    </span>
                  </div>
                  <p className="mt-1.5 text-[13px] leading-relaxed text-txt-mid">{c.detail}</p>
                </div>
              ))}
            </div>
            <div className="border-t border-ink-700 px-4 py-2 text-2xs text-txt-faint">
              {selectedFinding
                ? selectedFinding.evidence.join("  ·  ")
                : "Select a highlighted component to inspect evidence"}
            </div>
          </>
        )}
      </div>
    </div>
  );
}
