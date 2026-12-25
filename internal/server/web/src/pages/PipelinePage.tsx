import { useEffect, useRef, useState } from "react";
import {
  formatDuration,
  passElapsed,
  retryPipeline,
  stopPipeline,
  usePassInputs,
  usePassLog,
  usePipeline,
  type PipelinePassInvocation,
} from "../lib/pipeline";
import { navigate } from "../router";
import { routeToHash, type PipelinePass } from "../types";
import {
  IconCheckCircle,
  IconChevronDown,
  IconChevronRight,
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
      <div className="border-b border-ink-700 px-5 py-2.5">
        <div className="flex items-center gap-3">
          <h2 className="text-sm font-semibold text-txt-hi">{pass.title} — agent output</h2>
          <span className="font-mono text-2xs text-txt-faint">
            {pass.harness} · {pass.model} · attempt {pass.attempt}
            {running ? " · tailing…" : ""}
          </span>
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
        {pass.status === "failed" && pass.error ? (
          <div className="mt-0.5 truncate font-mono text-2xs text-crit" title={pass.error}>
            {pass.error}
          </div>
        ) : null}
      </div>
      <PassInputsSection projectID={projectID} pass={pass.name} running={running} />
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

/** Short human byte size ("812 B", "4.2 KB", "1.3 MB"). */
function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

/** Copy-to-clipboard affordance: shows a check for a moment after copying. */
function CopyButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="shrink-0 rounded border border-ink-500 px-1.5 py-0.5 text-2xs font-semibold text-txt-faint transition-colors hover:bg-ink-700 hover:text-txt-mid"
      title={`Copy ${label} to clipboard`}
      onClick={() => {
        void navigator.clipboard?.writeText(text).then(
          () => {
            setCopied(true);
            window.setTimeout(() => setCopied(false), 1200);
          },
          () => {},
        );
      }}
    >
      {copied ? "Copied" : "Copy"}
    </button>
  );
}

/**
 * One labelled block of the input inspector: a header (label, metadata,
 * copy button) above a monospaced, scrollable body. Used for the prompt,
 * each staged payload file, and the command line.
 */
function InputBlock({
  label,
  meta,
  text,
  defaultOpen,
}: {
  label: string;
  meta?: string;
  text: string;
  defaultOpen?: boolean;
}) {
  const [open, setOpen] = useState(defaultOpen ?? true);
  return (
    <div className="rounded-md border border-ink-700 bg-ink-800/40">
      <div className="flex items-center gap-2 px-2.5 py-1.5">
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
          onClick={() => setOpen((v) => !v)}
        >
          {open ? (
            <IconChevronDown size={12} className="shrink-0 text-txt-faint" />
          ) : (
            <IconChevronRight size={12} className="shrink-0 text-txt-faint" />
          )}
          <span className="text-2xs font-semibold text-txt-mid">{label}</span>
          {meta ? (
            <span className="truncate font-mono text-2xs text-txt-faint">{meta}</span>
          ) : null}
        </button>
        <CopyButton text={text} label={label} />
      </div>
      {open ? (
        <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-words border-t border-ink-700 px-2.5 py-2 font-mono text-2xs leading-4 text-txt-mid">
          {text}
        </pre>
      ) : null}
    </div>
  );
}

/**
 * Per-invocation input inspector (QALAMIO-65): everything a harness
 * invocation received — the rendered prompt, the staged payload files, and
 * the resolved command line — in a collapsible section above the stdout
 * pane. Collapsed by default; the capture lands at invocation start, so
 * the inputs are already queryable while the pass runs.
 */
function PassInputsSection({
  projectID,
  pass,
  running,
}: {
  projectID: string;
  pass: string;
  running: boolean;
}) {
  const inputs = usePassInputs(projectID, pass, running);
  const [open, setOpen] = useState(false);
  const invocations = inputs?.invocations ?? [];
  const fileCount = invocations.reduce((n, inv) => n + inv.files.length, 0);
  const totalBytes = invocations.reduce(
    (n, inv) => n + inv.files.reduce((m, f) => m + f.size, 0),
    0,
  );
  const summary =
    fileCount > 0
      ? `${fileCount} ${fileCount === 1 ? "file" : "files"} · ${formatBytes(totalBytes)}`
      : invocations.length > 0
        ? "prompt only"
        : running
          ? "waiting for the first invocation…"
          : "no payloads staged";
  return (
    <div className="border-b border-ink-700">
      <button
        type="button"
        className="flex w-full items-center gap-2 px-5 py-2 text-left"
        onClick={() => setOpen((v) => !v)}
      >
        {open ? (
          <IconChevronDown size={14} className="shrink-0 text-txt-faint" />
        ) : (
          <IconChevronRight size={14} className="shrink-0 text-txt-faint" />
        )}
        <span className="text-sm font-semibold text-txt-hi">Inputs</span>
        <span className="font-mono text-2xs text-txt-faint">{summary}</span>
        <span className="ml-auto text-2xs text-txt-faint">
          {open ? "hide what the harness received" : "prompt · payloads · command line"}
        </span>
      </button>
      {open ? (
        <div className="flex max-h-72 flex-col gap-2.5 overflow-auto px-5 pb-3">
          {invocations.length === 0 ? (
            <div className="text-2xs text-txt-faint">
              {running
                ? "No invocation captured yet — inputs appear the moment the harness starts."
                : "No harness invocation was captured for this pass."}
            </div>
          ) : (
            invocations.map((inv) => (
              <InvocationInputs key={inv.invocation} inv={inv} />
            ))
          )}
        </div>
      ) : null}
    </div>
  );
}

/** One invocation's inputs: prompt, staged payloads, command line. */
function InvocationInputs({ inv }: { inv: PipelinePassInvocation }) {
  const args = inv.args.length > 0 ? inv.args : null;
  return (
    <div className="flex flex-col gap-2">
      {invocationsLabel(inv.invocation)}
      {inv.prompt ? (
        <InputBlock label="Prompt" meta={`${formatBytes(inv.prompt.length)}`} text={inv.prompt} />
      ) : null}
      {inv.files.map((f) => (
        <InputBlock
          key={f.name}
          label={f.name}
          meta={`${formatBytes(f.size)}${f.truncated ? " · truncated" : ""}`}
          text={f.content}
        />
      ))}
      <InputBlock
        label="Command line"
        meta={inv.bin ? undefined : "test fake"}
        text={
          args
            ? `${inv.bin ? inv.bin + " " : ""}${
                inv.args.map((a) => (/\s/.test(a) ? JSON.stringify(a) : a)).join(" ")
              }${inv.dir ? `\n# cwd: ${inv.dir}` : ""}`
            : inv.dir
              ? `# cwd: ${inv.dir}`
              : "(not captured)"
        }
      />
    </div>
  );
}

function invocationsLabel(n: number) {
  return (
    <div className="font-mono text-2xs text-txt-faint">
      invocation {n}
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
