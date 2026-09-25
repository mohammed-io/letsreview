import { useState, type ReactNode } from "react";
import { useStack, projectIDFromHash } from "../../lib/api";
import { navigate } from "../../router";
import { routeToHash, type Layer, type ReviewFinding } from "../../types";
import { Chip, Dot } from "../../ui/kit";
import { IconChevronDown } from "../../ui/icons";
import { PipelineBanner } from "../../components/PipelineStatus";

const DOT_RED = "#f16a5f";
const DOT_GRAY = "#3f3f46";
const DOT_ORANGE = "#fb923c";

const fileChip =
  "rounded border border-ink-600 bg-ink-800 px-1.5 py-px font-mono text-2xs text-txt-mid";

const findingLabelTone: Record<string, "red" | "orange" | "blue" | "green" | "neutral"> = {
  Critical: "red",
  "Needs author action": "orange",
  Correctness: "blue",
  "Quick win": "green",
};

function stop(link: { preventDefault(): void }) {
  link.preventDefault();
}

function SubCardHeader({
  dotColor,
  title,
  right,
}: {
  dotColor: string;
  title: string;
  right?: ReactNode;
}) {
  return (
    <div className="flex items-center gap-2 px-3 py-2.5">
      <Dot color={dotColor} />
      <span className="text-sm font-medium text-txt-hi">{title}</span>
      {right ? <span className="ml-auto">{right}</span> : null}
    </div>
  );
}

const severityClass: Record<string, string> = {
  critical: "text-crit",
  major: "text-major",
  minor: "text-minor",
  trivial: "text-txt-faint",
};

/** Jump to the file a finding reports, inside the layer that holds it. */
function openFinding(f: ReviewFinding, layers: Layer[]) {
  // The findings JSON's layerId can drift from the live grouping (the branch
  // moved on); resolve the layer that actually contains the file.
  const layerId = layers.find((l) => l.files.some((x) => x.path === f.file))?.id ?? f.layerId;
  navigate(
    routeToHash({
      name: "files",
      file: f.file,
      projectID: projectIDFromHash() ?? undefined,
    }),
  );
}

function ReviewFindings() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  // Highest severity first; ties broken by file, then line.
  const SEV_RANK: Record<string, number> = { critical: 0, major: 1, minor: 2, trivial: 3 };
  const findings = [...entry.stack.findings].sort(
    (a, b) =>
      (SEV_RANK[a.severity] ?? 9) - (SEV_RANK[b.severity] ?? 9) ||
      a.file.localeCompare(b.file) ||
      a.line - b.line,
  );
  return (
    <div className="mt-4 divide-y divide-ink-700 rounded-lg border border-ink-700">
      <SubCardHeader
        dotColor={DOT_RED}
        title="Review findings"
        right={<Chip tone="neutral">{findings.length}</Chip>}
      />
      {findings.length === 0 ? (
        <div className="px-3 py-3">
          <PipelineBanner passName="review" what="Review findings" />
        </div>
      ) : null}
      {findings.map((f) => (
        <button
          key={f.id}
          type="button"
          onClick={() => openFinding(f, entry.stack.layers)}
          title="Open the file in its layer"
          className="block w-full px-3 py-3 text-left transition-colors hover:bg-ink-800/60"
        >
          <div className="flex items-center gap-1.5">
            <div className={`text-2xs font-semibold uppercase ${severityClass[f.severity] ?? "text-txt-faint"}`}>
              {f.severity}
            </div>
            <span className="font-mono text-[10px] text-txt-faint">{f.id}</span>
          </div>
          <p className="mt-1 text-sm font-medium text-txt-hi">{f.title}</p>
          <p className="mt-0.5 line-clamp-2 text-sm text-txt-mid">{f.detail}</p>
          <div className="mt-2 font-mono text-xs text-acc-blue">
            {f.file} · L{f.line}
          </div>
          <div className="mt-2 flex gap-1.5">
            {f.labels.map((l) => (
              <Chip key={l} tone={findingLabelTone[l] ?? "neutral"}>
                {l}
              </Chip>
            ))}
            <Chip tone="neutral">Layer {f.layerId}</Chip>
          </div>
        </button>
      ))}
    </div>
  );
}

function PreMergeChecks() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const preMergeChecks = entry.stack.preMergeChecks;
  return (
    <div className="mt-4 rounded-lg border border-ink-700">
      <SubCardHeader
        dotColor={DOT_GRAY}
        title="Pre-merge checks"
        right={<Chip tone="neutral">{preMergeChecks.severity}</Chip>}
      />
      <div className="px-3 py-3">
        <p className="text-sm text-txt-mid">{preMergeChecks.heading}</p>
        <p className="text-2xs text-txt-faint">{preMergeChecks.sub}</p>
        <div>
          {preMergeChecks.failed.map((c) => {
            const check =
              typeof c === "string" ? { name: c, status: "Failed" } : c;
            return (
              <div key={check.name} className="flex justify-between py-1 text-xs">
                <span>
                  <span className={check.status === "Failed" ? "text-crit" : "text-major"}>
                    {check.status}
                    {check.status === "Failed" ? ":" : " ·"}
                  </span>{" "}
                  <span className="text-txt-mid">{check.name}</span>
                </span>
              </div>
            );
          })}
        </div>
        <p className="mt-1 text-xs text-txt-lo">{preMergeChecks.passing} checks passing.</p>
      </div>
    </div>
  );
}

function CapabilityLayering() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const layers = entry.stack.layers;
  return (
    <div className="mt-4 rounded-lg border border-ink-700">
      <SubCardHeader
        dotColor={DOT_GRAY}
        title="Capability layering"
        right={<Chip tone="neutral">{layers.length} {layers.length === 1 ? "layer" : "layers"}</Chip>}
      />
      <div className="px-3 py-3">
        <div className="text-2xs font-semibold uppercase tracking-wide text-txt-faint">
          Grouping
        </div>
        <p className="mt-1 text-sm text-txt-mid">
          The layering pass groups the diff into product capabilities; the
          security and review passes run after it and map their findings onto
          these layers.
        </p>
        <div className="mt-3">
          <PipelineBanner passName="layers" what="Capability layers" />
        </div>
      </div>
    </div>
  );
}

function SecurityArchitectureReview() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const securityReview = entry.stack.securityReview;
  const securityConcerns = entry.stack.securityConcerns;
  return (
    <div className="mt-4 rounded-lg border border-ink-700">
      <SubCardHeader
        dotColor={DOT_ORANGE}
        title="Security architecture review"
        right={<Chip tone="orange">{securityReview.risk}</Chip>}
      />
      <div className="px-3 py-3">
        <div className="text-2xs font-semibold uppercase tracking-wide text-txt-faint">
          Assessment
        </div>
        <p className="mt-1 text-sm text-txt-mid">{securityReview.assessment}</p>
        <p className="mt-2 text-xs text-txt-faint">Review scope: {securityReview.scope}</p>

        {securityConcerns.length === 0 ? (
          <div className="mt-3">
            <PipelineBanner passName="security" what="Security analysis" />
          </div>
        ) : null}

        {securityConcerns.map((c) => (
          <div key={c.id} className="mt-3 rounded-lg border border-ink-700 bg-ink-900 p-3">
            <div>
              <Chip tone="purple">Security concern</Chip>
            </div>
            <p className="mt-1 text-sm text-txt-hi">{c.detail}</p>
            <div className="mt-2 flex flex-wrap items-center gap-2 text-xs">
              {c.files[0] ? <span className={fileChip}>{c.files[0]}</span> : null}
              {c.extra ? <span className={fileChip}>{c.extra}</span> : null}
              <Chip tone="red">{c.severity}</Chip>
              <Chip tone="neutral">{c.status}</Chip>
              <span className="text-2xs text-txt-faint">Layer {c.layerId}</span>
            </div>
            <div className="mt-1.5 flex flex-col gap-0.5">
              {c.evidence.map((ev) => (
                <span key={ev} className="font-mono text-[10px] text-txt-faint">
                  {ev}
                </span>
              ))}
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}

export default function SummaryCard() {
  const [open, setOpen] = useState(true);
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const summary = entry.stack.summary;
  return (
    <section className="mt-6 rounded-xl border border-ink-600 bg-ink-900/60">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-center gap-2 px-4 py-3 text-left"
      >
        <IconChevronDown
          size={14}
          className={`text-txt-lo transition-transform ${open ? "rotate-180" : ""}`}
        />
        <span className="text-sm font-medium text-txt-hi">Summary</span>
      </button>
      {open ? (
        <div className="px-4 pb-4">
          <div className="rounded-lg border border-ink-700 bg-ink-850 p-4">
            <h3 className="text-sm font-semibold text-txt-hi">What changed</h3>
            <p className="mt-1 text-sm leading-relaxed text-txt-mid">{summary.whatChanged}</p>

            <h3 className="mt-4 text-sm font-semibold text-txt-hi">Why it matters</h3>
            <p className="mt-1 text-sm leading-relaxed text-txt-mid">{summary.whyItMatters}</p>

            <div className="mt-4 flex gap-2">
              {summary.chips
                .filter((c) => c.label.trim() !== "")
                .map((c) => (
                  <Chip key={c.label} tone={c.tone}>
                    {c.label}
                  </Chip>
                ))}
            </div>

            <CapabilityLayering />
            <ReviewFindings />
            <PreMergeChecks />
            <SecurityArchitectureReview />
          </div>
        </div>
      ) : null}
    </section>
  );
}
