import { useId, useState } from "react";
import type { Diagram } from "../../types";
import { IconFit, IconRefresh, IconZoomIn, IconZoomOut } from "../../ui/icons";
import { IconBtn } from "../../ui/kit";

// ---------- SVG sequence diagram (pure, computed from data) ----------

const W = 900;
const MARGIN = 120;
const BOX_W = 160;
const BOX_H = 40;
const TOP = 16;
const MSG_H = 90;

function diagramWidth(d: Diagram): number {
  const n = d.participants.length;
  const step = n > 1 ? (W - MARGIN * 2) / (n - 1) : 0;
  const xs = d.participants.map((_, i) => MARGIN + i * step);
  // Extend past the rightmost lifeline so self-message labels never clip.
  let width = W;
  for (const m of d.messages) {
    if (!m.self) continue;
    const a = xs[m.from] ?? MARGIN;
    width = Math.max(width, Math.ceil(a + 56 + m.label.length * 8.4 + 24));
  }
  return width;
}

function SequenceDiagram({ d }: { d: Diagram }) {
  const markerId = "arw" + useId().replace(/[^a-zA-Z0-9]/g, "");
  const width = diagramWidth(d);
  const n = d.participants.length;
  const step = n > 1 ? (W - MARGIN * 2) / (n - 1) : 0;
  const xs = d.participants.map((_, i) => MARGIN + i * step);
  const msgTop = TOP + BOX_H + 34;
  const height = msgTop + d.messages.length * MSG_H + 30;

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={d.title}
      style={{ fontFamily: "Inter, sans-serif" }}
    >
      <defs>
        <marker
          id={markerId}
          viewBox="0 0 10 10"
          refX="9"
          refY="5"
          markerWidth="7"
          markerHeight="7"
          orient="auto"
        >
          <path d="M0 0L10 5L0 10z" fill="#8b8b94" />
        </marker>
      </defs>

      {d.participants.map((p, i) => (
        <g key={i}>
          <rect
            x={xs[i] - BOX_W / 2}
            y={TOP}
            width={BOX_W}
            height={BOX_H}
            rx={8}
            fill="#26262b"
            stroke="#3a3a41"
          />
          <text x={xs[i]} y={TOP + BOX_H / 2 + 5} textAnchor="middle" fontSize={16} fill="#ececee">
            {p.name}
          </text>
          <line
            x1={xs[i]}
            y1={TOP + BOX_H}
            x2={xs[i]}
            y2={height - 14}
            stroke="#3a3a41"
            strokeDasharray="4 4"
          />
        </g>
      ))}

      {d.messages.map((m, k) => {
        const y = msgTop + k * MSG_H;
        const a = xs[m.from] ?? MARGIN;
        const b = xs[m.to] ?? MARGIN;
        if (m.self) {
          return (
            <g key={k}>
              <path
                d={`M ${a} ${y} h 46 v 26 h -40`}
                fill="none"
                stroke="#8b8b94"
                strokeWidth={1.5}
                markerEnd={`url(#${markerId})`}
              />
              <text x={a + 56} y={y + 17} fontSize={14} fill="#b4b4bc">
                {m.label}
              </text>
            </g>
          );
        }
        return (
          <g key={k}>
            <line
              x1={a}
              y1={y}
              x2={b}
              y2={y}
              stroke="#8b8b94"
              strokeWidth={1.5}
              markerEnd={`url(#${markerId})`}
            />
            <text x={(a + b) / 2} y={y - 8} textAnchor="middle" fontSize={14} fill="#b4b4bc">
              {m.label}
            </text>
          </g>
        );
      })}
    </svg>
  );
}

// ---------- diagram card with zoom ----------

function DiagramCard({ d }: { d: Diagram }) {
  const [zoom, setZoom] = useState(100);
  const z = zoom / 100;
  const width = diagramWidth(d);

  return (
    <div className="mx-6 mb-10 overflow-visible rounded-lg border border-ink-700 bg-[#131316]">
      <div className="flex h-10 items-center border-b border-ink-700 px-3">
        <span className="text-sm text-txt-mid">{d.title}</span>
        <div className="ml-auto flex items-center gap-1">
          <span className="mr-1 text-xs text-txt-mid">{zoom}%</span>
          <IconBtn label="Zoom out" onClick={() => setZoom((v) => Math.max(50, v - 10))}>
            <IconZoomOut size={14} />
          </IconBtn>
          <IconBtn label="Zoom in" onClick={() => setZoom((v) => Math.min(200, v + 10))}>
            <IconZoomIn size={14} />
          </IconBtn>
          <IconBtn label="Fit to width" onClick={() => setZoom(100)}>
            <IconFit size={14} />
          </IconBtn>
          <IconBtn label="Reset view" onClick={() => setZoom(100)}>
            <IconRefresh size={14} />
          </IconBtn>
        </div>
      </div>
      <div className="overflow-auto p-8">
        <div style={{ width: width * z, height: "auto" }}>
          <div
            style={{ transform: `scale(${z})`, transformOrigin: "top left", width }}
            className="inline-block"
          >
            <SequenceDiagram d={d} />
          </div>
        </div>
      </div>
    </div>
  );
}

export function DiagramsView({ diagrams }: { diagrams: Diagram[] }) {
  if (diagrams.length === 0) {
    return (
      <div className="mx-6 mb-10 rounded-lg border border-ink-700 bg-[#131316] px-3 py-16 text-center text-sm text-txt-faint">
        No diagrams in this layer.
      </div>
    );
  }
  return (
    <>
      {diagrams.map((d, i) => (
        <DiagramCard key={i} d={d} />
      ))}
    </>
  );
}
