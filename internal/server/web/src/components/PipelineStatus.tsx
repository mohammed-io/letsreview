import { useState } from "react";
import { formatDuration, passElapsed, retryPipeline, usePassLog, usePipeline, usePipelineStreamLive } from "../lib/pipeline";
import { navigate } from "../router";
import { routeToHash, type PipelinePass } from "../types";
import { Chip, Dot } from "../ui/kit";
import { IconCheckCircle, IconRefresh, IconSpinner, IconX } from "../ui/icons";

const STATUS_DOT: Record<string, string> = {
  idle: "#6b6b74",
  pending: "#6b6b74",
  running: "#60a5fa",
  done: "#3fb970",
  failed: "#f16a5f",
};

function RetryButton({
  projectID,
  pass,
  label,
  disabledReason,
}: {
  projectID: string;
  pass?: string;
  label: string;
  /** When set, the button is disabled with this tooltip: a sibling pass is
   * still running, and the pipeline serializes retries behind live work. */
  disabledReason?: string;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <span className="inline-flex items-center gap-1.5">
      <button
        type="button"
        disabled={busy || !!disabledReason}
        title={disabledReason}
        onClick={() => {
          setBusy(true);
          setError(null);
          retryPipeline(projectID, pass)
            .catch((e: Error) => setError(e.message))
            .finally(() => setBusy(false));
        }}
        className="inline-flex items-center gap-1 rounded-md border border-ink-500 px-2 py-1 text-2xs text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi disabled:opacity-50"
      >
        <IconRefresh size={12} className={busy ? "animate-spin" : ""} />
        {busy ? "Starting…" : label}
      </button>
      {error ? <span className="text-2xs text-crit">{error}</span> : null}
    </span>
  );
}

/** A retry is only accepted once no pass is running (the server answers
 * 409 otherwise): name the blocker so the button doesn't look broken. */
function runningBlocker(passes: PipelinePass[]): string | undefined {
  const running = passes.find((p) => p.status === "running");
  return running
    ? `Waiting for ${running.title.toLowerCase()} to finish — retry lands then`
    : undefined;
}

/**
 * Inline generating/failed banner for one pipeline pass. Rendered by the page
 * that consumes the pass's artifact when that artifact is absent.
 */
export function PipelineBanner({ passName, what }: { passName: PipelinePass["name"]; what: string }) {
  const entry = usePipeline();
  if (entry.status !== "ready") return null;
  const pass = entry.snapshot.passes.find((p) => p.name === passName);
  if (!pass) return null;
  const { projectID } = entry;

  // Stale: the pass completed, but against a diff that has since changed.
  // The artifact is still served — labeled honestly as a previous run.
  if (pass.status === "done") {
    if (!entry.snapshot.stale) return null;
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-lg border border-acc-orange/40 bg-acc-orange/5 px-3 py-2.5">
        <IconRefresh size={14} className="shrink-0 text-acc-orange" />
        <p className="min-w-0 flex-1 text-xs text-txt-mid">
          <span className="font-medium text-txt-hi">{pass.title} is from a previous run.</span>{" "}
          The diff changed since it was generated, so {what.toLowerCase()} may be out of date.
        </p>
        <RetryButton projectID={projectID} pass={pass.name} label={`Regenerate ${pass.title.toLowerCase()}`} />
      </div>
    );
  }

  if (pass.status === "failed") {
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-lg border border-crit/40 bg-crit/5 px-3 py-2.5">
        <IconX size={14} className="shrink-0 text-crit" />
        <p className="min-w-0 flex-1 text-xs text-txt-mid">
          <span className="font-medium text-txt-hi">{pass.title} failed.</span>{" "}
          {what} unavailable.
          {pass.error ? <span className="mt-0.5 block font-mono text-[10px] text-txt-faint">{pass.error}</span> : null}
        </p>
        <RetryButton
          projectID={projectID}
          pass={pass.name}
          label={`Retry ${pass.title.toLowerCase()}`}
        />
      </div>
    );
  }

  if (pass.status === "running") {
    return (
      <div className="flex flex-wrap items-center gap-2 rounded-lg border border-ink-600 bg-ink-850 px-3 py-2.5">
        <IconSpinner size={14} className="shrink-0 text-acc-blue" />
        <p className="min-w-0 flex-1 text-xs text-txt-mid">
          <span className="font-medium text-txt-hi">{pass.title} is being generated…</span>{" "}
          {what} will appear here when it lands.
          <span className="mt-0.5 block font-mono text-[10px] text-txt-faint">
            {pass.harness} · {pass.model} · {formatDuration(passElapsed(pass))}
            {pass.attempt > 1 ? ` · attempt ${pass.attempt}` : ""}
          </span>
        </p>
      </div>
    );
  }

  // pending (queued behind earlier passes) — no timer: it has not started.
  // "Generate now" resumes the whole tail, which still needs every pass
  // idle; per-pass retries have no such gate.
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-ink-600 bg-ink-850 px-3 py-2.5">
      <Dot color={STATUS_DOT.pending} />
      <p className="min-w-0 flex-1 text-xs text-txt-mid">
        <span className="font-medium text-txt-hi">{pass.title} is queued.</span>{" "}
        It generates after the earlier passes land; {what} appears here then.
      </p>
      <RetryButton
        projectID={projectID}
        label="Generate now"
        disabledReason={runningBlocker(entry.snapshot.passes)}
      />
    </div>
  );
}

/**
 * Extracts a pass's input coverage from its log (QALAMIO-62): the host logs
 * "<pass> coverage: N files with content, M elided" when the prompt is
 * rendered. Surfaced wherever zero-findings states render, so an empty
 * result never reads as a clean bill of health when the context budget
 * elided most of the diff.
 */
function passCoverage(log: string | undefined): string | null {
  const m = log?.match(/(\w+) coverage: (\d+) files? with content, (\d+) elided/);
  return m ? `${m[2]} ${m[2] === "1" ? "file" : "files"} with content, ${m[3]} elided in the prompt context` : null;
}

/**
 * Inline hint for a pass that completed but produced nothing for this view
 * (the model returned empty output — the pass never failed, so the regular
 * banner stays hidden). Offers a lone-pass regenerate against the same
 * snapshot. Hidden while the pass runs/fails — the banner covers those.
 */
export function EmptyPassHint({ passName, what, label }: { passName: PipelinePass["name"]; what: string; label: string }) {
  const entry = usePipeline();
  const passLog = usePassLog(entry.status === "ready" ? entry.projectID : "", passName, false, entry.status === "ready");
  if (entry.status !== "ready") return null;
  const pass = entry.snapshot.passes.find((p) => p.name === passName);
  if (!pass || pass.status !== "done" || entry.snapshot.stale) return null;
  const coverage = passCoverage(passLog?.log);
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-ink-600 bg-ink-850/60 px-3 py-2.5">
      <IconRefresh size={14} className="shrink-0 text-txt-lo" />
      <p className="min-w-0 flex-1 text-xs text-txt-mid">
        <span className="font-medium text-txt-hi">No {what} were generated.</span>{" "}
        The {pass.title.toLowerCase()} pass finished without any — regenerate it against the same diff.
        {coverage ? (
          <span className="mt-0.5 block font-mono text-[10px] text-txt-faint">Coverage: {coverage}.</span>
        ) : null}
      </p>
      <RetryButton projectID={entry.projectID} pass={pass.name} label={label} />
    </div>
  );
}

/**
 * Inline notice for pages that are already showing a pass's data from the
 * previous run while that pass regenerates. Disappears once the pass lands.
 */
export function PreviousRunNotice({ passName, what }: { passName: PipelinePass["name"]; what: string }) {
  const entry = usePipeline();
  if (entry.status !== "ready") return null;
  const pass = entry.snapshot.passes.find((p) => p.name === passName);
  if (!pass || pass.status === "done" || pass.status === "failed") return null;
  return (
    <div className="mb-3 flex items-center gap-2 rounded-lg border border-ink-600 bg-ink-850 px-3 py-2 text-xs text-txt-mid">
      <IconSpinner size={13} className="shrink-0 text-acc-blue" />
      <span>
        <b className="font-medium text-txt-hi">{pass.title} is regenerating</b> — this view shows
        data from the previous run until the new {what} land.
      </span>
      <span className="ml-auto font-mono text-2xs text-txt-faint">
        {pass.harness} · {formatDuration(passElapsed(pass))}
      </span>
    </div>
  );
}

/** Sidebar card: overall pipeline state with per-pass timings. Pass titles
 * link to the pipeline page (agent output per pass). */
export function PipelineCard() {
  const entry = usePipeline();
  // Hooks before any early return: the card mounts/unmounts whole, but a
  // loading→ready flip must not reorder hook calls.
  const liveProject = entry.status === "ready" ? entry.projectID : null;
  const live = usePipelineStreamLive(liveProject);
  if (entry.status !== "ready") return null;
  const { snapshot, projectID } = entry;
  if (snapshot.overall === "idle") return null;
  const regenerating = snapshot.overall === "running" || snapshot.overall === "pending";
  return (
    <div className="rounded-lg border border-ink-700 bg-ink-900 px-2.5 py-2 mb-2">
      <div className="flex items-center gap-1.5">
        <Dot color={STATUS_DOT[snapshot.overall] ?? STATUS_DOT.pending} />
        <span className="text-[13px] text-txt-hi">Generation</span>
        {live ? (
          <span
            className="rounded border border-acc-blue/40 px-1 py-px font-mono text-[9px] uppercase tracking-wide text-acc-blue"
            title="Updates arrive over the live pipeline stream; the 2s poll is paused"
          >
            live
          </span>
        ) : null}
        <span className="ml-auto text-2xs capitalize text-txt-faint">{snapshot.overall}</span>
      </div>
      {regenerating ? (
        <p className="mt-1 text-2xs leading-4 text-txt-faint">
          Regenerating — data below is from the previous run until each pass lands.
        </p>
      ) : null}
      <div className="mt-1.5 flex flex-col gap-1">
        {snapshot.passes.map((p) => (
          <div key={p.name} className="flex items-center gap-1.5 text-2xs">
            {p.status === "running" ? (
              <IconSpinner size={12} className="shrink-0 text-acc-blue" />
            ) : p.status === "done" ? (
              <IconCheckCircle size={12} className="shrink-0 text-acc-green" />
            ) : p.status === "failed" ? (
              <IconX size={12} className="shrink-0 text-crit" />
            ) : (
              <Dot color={STATUS_DOT[p.status] ?? STATUS_DOT.pending} />
            )}
            <button
              type="button"
              className="min-w-0 flex-1 truncate text-left text-txt-mid transition-colors hover:text-txt-hi focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
              title={`Open ${p.title} output`}
              onClick={() => navigate(routeToHash({ name: "pipeline", pass: p.name, projectID }))}
            >
              {p.title}
            </button>
            <span className="shrink-0 font-mono text-txt-faint">
              {p.status === "done" || p.status === "failed" || p.status === "running"
                ? formatDuration(passElapsed(p))
                : "—"}
            </span>
            {p.status === "failed" ? (
              <RetryButton projectID={projectID} pass={p.name} label="Retry" />
            ) : null}
          </div>
        ))}
      </div>
      {snapshot.stale && snapshot.overall === "done" ? (
        <div className="mt-1.5 flex items-center gap-1.5">
          <span className="text-2xs text-acc-orange">Diff changed since this run.</span>
          <RetryButton projectID={projectID} pass="layers" label="Regenerate" />
        </div>
      ) : null}
    </div>
  );
}
