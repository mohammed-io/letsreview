import { useEffect, useRef, useState } from "react";
import {
  formatDuration,
  passElapsed,
  retryPipeline,
  stopPipeline,
  usePassLog,
  usePipeline,
} from "../lib/pipeline";
import { navigate } from "../router";
import { routeToHash, type PipelinePass } from "../types";
import {
  IconCheckCircle,
  IconRefresh,
  IconStop,
  IconSpinner,
  IconX,
} from "../ui/icons";

const STATUS_DOT: Record<string, string> = {
  idle: "#6b6b74",
  pending: "#6b6b74",
  running: "#60a5fa",
  done: "#3fb970",
  failed: "#f16a5f",
};

const PASS_TITLES: Record<string, string> = {
  layers: "Layering",
  describe: "Summaries",
  security: "Security analysis",
  review: "Code review",
  diagrams: "Diagrams",
};

/**
 * CI-style pipeline page: every pass of the newest run on the left, the
 * selected pass's captured agent stdout on the right (QALAMIO-52). The
 * log tails while the pass runs and stays readable afterwards.
 */
export default function PipelinePage({
  projectID,
  pass: passParam,
}: {
  projectID?: string;
  pass?: string;
}) {
  const entry = usePipeline();

  if (!projectID) {
    return <CenterNote text="Open a project to see its pipeline." />;
  }
  if (entry.status !== "ready") {
    return (
      <CenterNote
        text={entry.status === "loading" ? "Loading pipeline…" : "Pipeline status unavailable."}
      />
    );
  }
  const { snapshot } = entry;
  if (snapshot.overall === "idle") {
    return (
      <CenterNote text="No pipeline has run for this project yet — start one from the overview page." />
    );
  }

  const selected = passParam
    ? snapshot.passes.find((p) => p.name === passParam)
    : undefined;
  const selectPass = (pass: string) =>
    navigate(routeToHash({ name: "pipeline", pass, projectID }));

  return (
    <div className="flex h-full min-w-0 flex-1 flex-row bg-[#0d0d0f]">
      <aside className="flex w-[340px] shrink-0 flex-col border-r border-ink-700">
        <div className="border-b border-ink-700 px-4 py-3">
          <h1 className="text-sm font-semibold text-txt-hi">Pipeline</h1>
          <p className="mt-0.5 text-2xs capitalize text-txt-faint">
            {snapshot.overall}
            {snapshot.stale ? " · diff changed since this run" : ""}
          </p>
        </div>
        <div className="flex min-h-0 flex-1 flex-col gap-0.5 overflow-y-auto p-2">
          {snapshot.passes.map((p) => {
            const active = selected?.name === p.name;
            return (
              <div
                key={p.name}
                className={`flex items-center gap-2 rounded-lg px-2.5 py-2 text-xs transition-colors ${
                  active ? "bg-ink-700 text-txt-hi" : "text-txt-mid hover:bg-ink-800"
                }`}
              >
                {p.status === "running" ? (
                  <IconSpinner size={13} className="shrink-0 text-acc-blue" />
                ) : p.status === "done" ? (
                  <IconCheckCircle size={13} className="shrink-0 text-acc-green" />
                ) : p.status === "failed" ? (
                  <IconX size={13} className="shrink-0 text-crit" />
                ) : (
                  <span
                    className="h-2 w-2 shrink-0 rounded-full"
                    style={{ background: STATUS_DOT[p.status] ?? STATUS_DOT.pending }}
                  />
                )}
                <button
                  type="button"
                  className="min-w-0 flex-1 truncate text-left hover:text-txt-hi focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
                  title={`Open ${p.title} output`}
                  onClick={() => selectPass(p.name)}
                >
                  {p.title}
                </button>
                <span className="shrink-0 font-mono text-2xs text-txt-faint">
                  {p.status === "done" || p.status === "failed" || p.status === "running"
                    ? formatDuration(passElapsed(p))
                    : "—"}
                </span>
                {p.status === "failed" ? (
                  <button
                    type="button"
                    className="shrink-0 rounded border border-ink-500 px-1.5 py-0.5 text-2xs text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
                    onClick={() => void retryPipeline(projectID, p.name)}
                  >
                    Retry
                  </button>
                ) : null}
              </div>
            );
          })}
        </div>
        {snapshot.stale && snapshot.overall === "done" ? (
          <div className="border-t border-ink-700 px-4 py-2.5">
            <button
              type="button"
              className="w-full rounded-md border border-acc-orange/40 px-2 py-1.5 text-2xs font-semibold text-acc-orange transition-colors hover:bg-acc-orange/10"
              onClick={() => void retryPipeline(projectID, "layers")}
            >
              Regenerate on the current diff
            </button>
          </div>
        ) : null}
      </aside>
      <main className="min-w-0 flex-1 overflow-y-auto">
        {selected ? (
          <PassLogPane projectID={projectID} pass={selected} />
        ) : (
          <CenterNote text="Select a pass to read its agent output." />
        )}
      </main>
    </div>
  );
}

/** One pass's log pane: header metadata plus the tail-following output. */
function PassLogPane({
  projectID,
  pass,
}: {
  projectID: string;
  pass: PipelinePass;
}) {
  const running = pass.status === "running";
  const log = usePassLog(projectID, pass.name, running);
  const preRef = useRef<HTMLPreElement | null>(null);
  const [stopping, setStopping] = useState(false);

  useEffect(() => {
    if (running && preRef.current) {
      preRef.current.scrollTop = preRef.current.scrollHeight;
    }
  }, [log, running]);

  const stop = async () => {
    setStopping(true);
    try {
      await stopPipeline(projectID);
    } catch {
      // The SSE pass events carry the real outcome; a failed stop request
      // (e.g. the run finished first) needs no extra UI state here.
    } finally {
      setStopping(false);
    }
  };

  return (
    <div className="flex h-full flex-col">
      <div className="flex items-center gap-3 border-b border-ink-700 px-5 py-2.5">
        <h2 className="text-sm font-semibold text-txt-hi">{pass.title} — agent output</h2>
        <span className="font-mono text-2xs text-txt-faint">
          {pass.harness} · {pass.model} · attempt {pass.attempt}
          {running ? " · tailing…" : ""}
        </span>
        {pass.status === "failed" && pass.error ? (
          <span className="ml-auto truncate font-mono text-2xs text-crit" title={pass.error}>
            {pass.error}
          </span>
        ) : null}
        {running ? (
          <button
            type="button"
            className={`ml-auto flex shrink-0 items-center gap-1.5 rounded-md border px-2.5 py-1 text-2xs font-semibold transition-colors ${
              stopping
                ? "cursor-wait border-ink-500 text-txt-faint"
                : "border-crit/50 text-crit hover:bg-crit/10"
            }`}
            disabled={stopping}
            title="Gracefully stop this pass (SIGTERM to the harness process group, SIGKILL after 3s)"
            onClick={() => void stop()}
          >
            {stopping ? <IconSpinner size={12} /> : <IconStop size={12} />}
            {stopping ? "Stopping…" : "Stop"}
          </button>
        ) : null}
      </div>
      <pre
        ref={preRef}
        className="min-h-0 flex-1 overflow-auto whitespace-pre-wrap break-words px-5 py-4 font-mono text-xs leading-5 text-txt-mid"
      >
        {log?.log
          ? log.log
          : running
            ? "Waiting for the first harness output…"
            : "No output was captured for this pass."}
      </pre>
      {log?.truncated ? (
        <div className="border-t border-ink-700 px-5 py-1.5 text-2xs text-acc-orange">
          Log truncated — only the tail was kept.
        </div>
      ) : null}
    </div>
  );
}

function CenterNote({ text }: { text: string }) {
  return (
    <div className="flex h-full min-w-0 flex-1 items-center justify-center">
      <p className="text-sm text-txt-faint">{text}</p>
    </div>
  );
}
