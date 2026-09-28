import { useMemo, useState, type ReactNode } from "react";
import { useStack, projectIDFromHash } from "../../lib/api";
import { useStackFile } from "../../lib/layer-api";
import { navigate } from "../../router";
import { routeToHash, type ReviewFinding } from "../../types";
import { Chip, Dot } from "../../ui/kit";
import { IconChevronDown } from "../../ui/icons";
import { EmptyPassHint, PipelineBanner } from "../../components/PipelineStatus";
import { parseUnifiedDiff } from "../files/parseDiff";
import { FindingBlock } from "../layer/blocks";
import { findingContext, isSimplification } from "../layer/finding-context";

const DOT_RED = "#f16a5f";
const DOT_GRAY = "#3f3f46";
const DOT_ORANGE = "#fb923c";

const fileChip =
  "rounded border border-ink-600 bg-ink-800 px-1.5 py-px font-mono text-2xs text-txt-mid";

const SEV_RANK: Record<string, number> = { critical: 0, major: 1, minor: 2, trivial: 3 };

/** Defects before optional simplifications; then severity, then line order. */
function byTriage(a: ReviewFinding, b: ReviewFinding): number {
  const advA = isSimplification(a) ? 1 : 0;
  const advB = isSimplification(b) ? 1 : 0;
  return advA - advB || (SEV_RANK[a.severity] ?? 9) - (SEV_RANK[b.severity] ?? 9) || a.line - b.line;
}

/** Jump to the finding's exact line in the files diff; back returns here. */
function openFinding(f: ReviewFinding) {
  navigate(
    routeToHash({
      name: "files",
      file: f.file,
      line: f.line || undefined,
      projectID: projectIDFromHash() ?? undefined,
    }),
  );
}

/** One file's findings. The file's diff (single-file endpoint, cached) feeds
 * the code-context previews; a file whose diff never loads still lists its
 * findings — just without snippets. */
function FindingFileGroup({
  file,
  findings,
}: {
  file: string;
  findings: ReviewFinding[];
}) {
  const entry = useStackFile(file);
  const sections = useMemo(
    () => (entry.status === "ready" ? parseUnifiedDiff(entry.file.diff) : []),
    [entry],
  );
  const slash = file.lastIndexOf("/");
  const dir = slash === -1 ? "" : file.slice(0, slash + 1);
  const base = slash === -1 ? file : file.slice(slash + 1);
  return (
    <div className="px-3 py-3">
      <div className="flex items-center gap-2">
        <span className="min-w-0 truncate font-mono text-xs" title={file}>
          <span className="text-txt-faint">{dir}</span>
          <span className="font-medium text-txt-hi">{base}</span>
        </span>
        <Chip tone="neutral">{findings.length}</Chip>
      </div>
      <div className="mt-2 flex flex-col gap-2">
        {findings.map((f) => (
          <FindingBlock
            key={f.id}
            finding={f}
            showLine
            context={findingContext(sections, f)}
            onOpen={() => openFinding(f)}
          />
        ))}
      </div>
    </div>
  );
}

function ReviewFindings() {
  const entry = useStack();
  if (entry.status !== "ready") return null;
  const findings = [...entry.stack.findings].sort(byTriage);
  // Grouped by file so a long path reads once and its findings stack under
  // it, worst first within the group.
  const groups = new Map<string, ReviewFinding[]>();
  for (const f of findings) {
    groups.set(f.file, [...(groups.get(f.file) ?? []), f]);
  }
  return (
    <div className="mt-4 divide-y divide-ink-700 rounded-lg border border-ink-700">
      <SubCardHeader
        dotColor={DOT_RED}
        title="Review findings"
        right={<Chip tone="neutral">{findings.length}</Chip>}
      />
      {findings.length === 0 ? (
        <div className="flex flex-col gap-2 px-3 py-3">
          {/* Queued / running / failed / previous-run banner; EmptyPassHint
              adds the completed-but-empty case, so a clean pass never reads
              as a failed one. */}
          <PipelineBanner passName="review" what="Review findings" />
          <EmptyPassHint passName="review" what="review findings" label="Generate findings" />
        </div>
      ) : (
        [...groups.entries()].map(([file, fs]) => <FindingFileGroup key={file} file={file} findings={fs} />)
      )}
    </div>
  );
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
