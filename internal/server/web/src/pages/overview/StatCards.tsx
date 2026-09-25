import type { ReactNode } from "react";
import { useStack } from "../../lib/api";
import type { Layer } from "../../types";
import { Dot } from "../../ui/kit";

const BAR_GRAY = "#3f3f46";
const SEG_RED = "#f16a5f";
const SEG_ORANGE = "#fb923c";
const SEG_YELLOW = "#eab308";

function StatCard({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="rounded-xl border border-ink-600 bg-ink-900/60 p-4">
      <div className="text-sm text-txt-mid">{title}</div>
      <div className="mt-3 rounded-lg border border-ink-700 bg-ink-850 p-3">{children}</div>
    </div>
  );
}

function BigNumber({ value, unit }: { value: number | string; unit: string }) {
  return (
    <div className="flex items-baseline gap-1.5">
      <span className="text-[28px] font-bold leading-none text-txt-hi">{value}</span>
      <span className="text-sm text-txt-lo">{unit}</span>
    </div>
  );
}

function SegmentedBar({ children }: { children: ReactNode }) {
  return (
    <div className="mt-2 flex h-1.5 gap-0.5 overflow-hidden rounded-full">
      {children}
    </div>
  );
}

function LayersBar({ layers }: { layers: Layer[] }) {
  // One segment per layer, in stack order. A segment lights up when that
  // layer carries findings — red for critical/major, yellow for minor — and
  // stays gray when the layer is clean, so the bar "fills" with findings.
  return (
    <SegmentedBar>
      {layers.map((l) => {
        const serious = (l.critical ?? 0) + (l.major ?? 0);
        const mild = (l.minor ?? 0) + (l.trivial ?? 0);
        const color = serious > 0 ? SEG_RED : mild > 0 ? SEG_YELLOW : BAR_GRAY;
        return <div key={l.id} className="h-full flex-1" style={{ background: color }} />;
      })}
    </SegmentedBar>
  );
}

function FilesBar() {
  return (
    <SegmentedBar>
      <div
        className="h-full"
        style={{ width: "92%", background: "linear-gradient(to right, #34d399, #10b981)" }}
      />
      <div className="h-full" style={{ width: "3%", background: SEG_RED }} />
      <div className="h-full flex-1" style={{ background: BAR_GRAY }} />
    </SegmentedBar>
  );
}

function SeverityBar({
  critical,
  major,
  minor,
  trivial,
  total,
}: {
  critical: number;
  major: number;
  minor: number;
  trivial: number;
  total: number;
}) {
  const pct = (n: number) => `${total > 0 ? (n / total) * 100 : 0}%`;
  return (
    <SegmentedBar>
      <div className="h-full" style={{ width: pct(critical), background: SEG_RED }} />
      <div className="h-full" style={{ width: pct(major), background: SEG_ORANGE }} />
      <div className="h-full" style={{ width: pct(minor), background: SEG_YELLOW }} />
      <div className="h-full flex-1" style={{ background: BAR_GRAY }} />
    </SegmentedBar>
  );
}

export default function StatCards() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const { layers, files, severity } = entry.stack.overviewStats;
  const stackLayers = entry.stack.layers;
  return (
    <div className="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-3">
      <StatCard title="Layers">
        <BigNumber value={layers.count} unit="layers" />
        <LayersBar layers={stackLayers} />
        <div className="mt-2 text-2xs text-txt-lo">{layers.note}</div>
      </StatCard>

      <StatCard title="Files changed">
        <BigNumber value={files.count} unit="files" />
        <FilesBar />
        <div className="mt-2 flex gap-2 text-2xs">
          <span className="text-acc-green">{files.added}</span>
          <span className="text-crit">{files.removed}</span>
        </div>
      </StatCard>

      <StatCard title="Severity findings">
        <BigNumber value={severity.count} unit="findings" />
        <SeverityBar
          critical={severity.critical}
          major={severity.major}
          minor={severity.minor}
          trivial={severity.trivial}
          total={severity.count}
        />
        <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-2xs text-txt-lo">
          <span className="flex items-center gap-1.5">
            <Dot color={SEG_RED} />
            {severity.critical} Critical
          </span>
          <span className="flex items-center gap-1.5">
            <Dot color={SEG_ORANGE} />
            {severity.major}
          </span>
          <span className="flex items-center gap-1.5">
            <Dot color={SEG_YELLOW} />
            {severity.minor}
          </span>
          <span className="flex items-center gap-1.5">
            <Dot color={BAR_GRAY} />
            {severity.trivial}
          </span>
        </div>
      </StatCard>
    </div>
  );
}
