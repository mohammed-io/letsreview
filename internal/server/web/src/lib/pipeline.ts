import { useEffect, useReducer } from "react";
import { keys, queryClient, useProjectID } from "./query";
import { useQuery } from "@tanstack/react-query";
import type { PipelinePass, PipelineSnapshot } from "../types";

/** One pass's captured agent stdout (CI-style log, QALAMIO-52). */
export interface PipelinePassLog {
  pass: string;
  runId: string;
  state: string;
  log: string;
  truncated: boolean;
  updatedAt?: number;
}

async function fetchPassLog(
  projectID: string,
  pass: string,
): Promise<PipelinePassLog> {
  const res = await fetch(
    `/api/projects/${projectID}/change-stack/pipeline/log?pass=${encodeURIComponent(pass)}`,
  );
  if (!res.ok) throw new Error(`pass log: ${res.status}`);
  return (await res.json()) as PipelinePassLog;
}

/**
 * Captured agent stdout for one pass of the current run. While the pass is
 * running the query tails the endpoint every 2s; when idle it fetches once
 * per open. Pass `enabled: false` to defer the fetch (no project yet).
 */
export function usePassLog(
  projectID: string,
  pass: string,
  running: boolean,
  enabled = true,
): PipelinePassLog | undefined {
  const live = usePipelineStreamLive(projectID);
  const query = useQuery({
    queryKey: keys.passLog(projectID, pass),
    queryFn: () => fetchPassLog(projectID, pass),
    // SSE log frames update the cache while the stream is open; the poll
    // is only the fallback for a closed stream.
    refetchInterval: running && !live ? 2_000 : false,
    enabled: enabled && !!projectID,
  });
  return query.data;
}

/** One captured invocation of a pass: prompt, command line, staged files. */
export interface PipelinePassInputFile {
  name: string;
  size: number;
  truncated: boolean;
  content: string;
}

export interface PipelinePassInvocation {
  invocation: number;
  bin: string;
  args: string[];
  dir: string;
  prompt: string;
  files: PipelinePassInputFile[];
}

/** One pass's captured inputs (per-invocation inspector, QALAMIO-65). */
export interface PipelinePassInputs {
  pass: string;
  runId: string;
  state: string;
  invocations: PipelinePassInvocation[];
}

async function fetchPassInputs(
  projectID: string,
  pass: string,
): Promise<PipelinePassInputs> {
  const res = await fetch(
    `/api/projects/${projectID}/change-stack/pipeline/inputs?pass=${encodeURIComponent(pass)}`,
  );
  if (!res.ok) throw new Error(`pass inputs: ${res.status}`);
  return (await res.json()) as PipelinePassInputs;
}

/**
 * Captured inputs for one pass of the current run (QALAMIO-65). Each
 * invocation's capture is immutable once written, but a running pass can
 * start further invocations (second opinions), so while the pass runs the
 * query re-polls every 2s (stream-open pauses it, like the log); when idle
 * it fetches once per open.
 */
export function usePassInputs(
  projectID: string,
  pass: string,
  running: boolean,
): PipelinePassInputs | undefined {
  const live = usePipelineStreamLive(projectID);
  const query = useQuery({
    queryKey: keys.passInputs(projectID, pass),
    queryFn: () => fetchPassInputs(projectID, pass),
    refetchInterval: running && !live ? 2_000 : false,
  });
  return query.data;
}

/**
 * Live pipeline snapshot for the current project.
 *
 * Two transport layers, one cache:
 *  - Server-Sent Events (GET .../pipeline/stream) while a run is active:
 *    a snapshot event on connect, incremental pass events per transition,
 *    and a terminal done event — each written straight into the query
 *    cache, so the 2s poll pauses while the stream is live.
 *  - the 2s TanStack poll, which stays the fallback: it runs whenever the
 *    stream is not open (idle/terminal state, stream error, non-JS agents),
 *    and a stream error just closes the source and lets polling resume.
 */
export type PipelineEntry =
  | { status: "loading" }
  | { status: "ready"; snapshot: PipelineSnapshot; projectID: string }
  | { status: "error"; projectID: string | null };

async function fetchPipeline(projectID: string): Promise<PipelineSnapshot> {
  const res = await fetch(
    `/api/projects/${projectID}/change-stack/pipeline`,
  );
  if (!res.ok) throw new Error(String(res.status));
  return (await res.json()) as PipelineSnapshot;
}

// --- SSE stream (one shared EventSource per project, module-scoped) -------

let stream: { projectID: string; es: EventSource } | null = null;
const streamListeners = new Set<() => void>();

function notifyStreamListeners() {
  for (const l of streamListeners) l();
}

function streamProject(): string | null {
  return stream?.projectID ?? null;
}

function closePipelineStream() {
  if (!stream) return;
  stream.es.close();
  stream = null;
  notifyStreamListeners();
}

function applySnapshot(projectID: string, data: string) {
  try {
    queryClient.setQueryData<PipelineSnapshot>(
      keys.pipeline(projectID),
      JSON.parse(data) as PipelineSnapshot,
    );
  } catch {
    // Malformed frame: the poll re-baselines within 2s once the stream closes.
  }
}

/** One pass transition: replace that pass's state, take the event's overall. */
function applyPass(projectID: string, data: string) {
  const snap = queryClient.getQueryData<PipelineSnapshot>(
    keys.pipeline(projectID),
  );
  if (!snap) {
    // No cached baseline (page loaded mid-run without a poll yet): a full
    // refetch reconstructs it.
    void queryClient.invalidateQueries({ queryKey: keys.pipeline(projectID) });
    return;
  }
  try {
    const ev = JSON.parse(data) as { pass: PipelinePass; overall: PipelineSnapshot["overall"] };
    const passes = snap.passes.some((p) => p.name === ev.pass.name)
      ? snap.passes.map((p) => (p.name === ev.pass.name ? ev.pass : p))
      : snap.passes;
    queryClient.setQueryData<PipelineSnapshot>(keys.pipeline(projectID), {
      ...snap,
      passes,
      overall: ev.overall,
      updatedAt: new Date().toISOString(),
    });
  } catch {
    void queryClient.invalidateQueries({ queryKey: keys.pipeline(projectID) });
  }
}

function applyDone(projectID: string, data: string) {
  try {
    const done = JSON.parse(data) as { snapshot: PipelineSnapshot };
    queryClient.setQueryData<PipelineSnapshot>(
      keys.pipeline(projectID),
      done.snapshot,
    );
  } catch {
    void queryClient.invalidateQueries({ queryKey: keys.pipeline(projectID) });
  }
}

/** One pass-log frame: replace the cached log for that pass (full frames). */
function applyLog(projectID: string, data: string) {
  try {
    const ev = JSON.parse(data) as { pass: string; log: string };
    const prev = queryClient.getQueryData<PipelinePassLog>(
      keys.passLog(projectID, ev.pass),
    );
    queryClient.setQueryData<PipelinePassLog>(keys.passLog(projectID, ev.pass), {
      pass: ev.pass,
      runId: prev?.runId ?? "",
      state: prev?.state ?? "running",
      log: ev.log,
      truncated: prev?.truncated ?? false,
    });
  } catch {
    // Malformed frame: the next poll snapshot re-baselines the log.
  }
}

function openPipelineStream(projectID: string) {
  if (stream?.projectID === projectID) return;
  closePipelineStream();
  const es = new EventSource(
    `/api/projects/${projectID}/change-stack/pipeline/stream`,
  );
  stream = { projectID, es };
  const finish = () => {
    if (stream?.es === es) closePipelineStream();
  };
  es.addEventListener("snapshot", (e) => applySnapshot(projectID, (e as MessageEvent).data));
  es.addEventListener("pass", (e) => applyPass(projectID, (e as MessageEvent).data));
  es.addEventListener("log", (e) => applyLog(projectID, (e as MessageEvent).data));
  es.addEventListener("done", (e) => {
    applyDone(projectID, (e as MessageEvent).data);
    finish(); // terminal: server closed its side too
  });
  // Error / non-2xx: fall back to the 2s polling path (it resumes on the
  // next render). The next active run opens a fresh stream.
  es.onerror = finish;
  notifyStreamListeners();
}

/** True while the project's SSE stream is open (the poll is paused). */
export function usePipelineStreamLive(projectID: string | null): boolean {
  const [, tick] = useReducer((x: number) => x + 1, 0);
  useEffect(() => {
    const listener = () => tick();
    streamListeners.add(listener);
    return () => {
      streamListeners.delete(listener);
    };
  }, []);
  return !!projectID && streamProject() === projectID;
}

/** Live pipeline snapshot for the current project (poll every 2s or stream). */
export function usePipeline(): PipelineEntry {
  const projectID = useProjectID();
  const streaming = usePipelineStreamLive(projectID);
  const query = useQuery({
    queryKey: projectID
      ? keys.pipeline(projectID)
      : (["pipeline", "none"] as const),
    enabled: !!projectID,
    // The SSE stream owns freshness while it is open; polling stays the
    // fallback for idle/terminal states and stream errors.
    refetchInterval: streaming ? false : 2000,
    queryFn: () => fetchPipeline(projectID!),
  });

  // Stream lifecycle follows the polled snapshot: open while a run is
  // active, close when it turns terminal/idle (a done event closes it
  // first — this only catches polled transitions and route switches).
  useEffect(() => {
    if (!projectID || !query.data) return;
    const active = query.data.overall === "running" || query.data.overall === "pending";
    if (active && streamProject() !== projectID) {
      openPipelineStream(projectID);
    } else if (!active && streamProject() === projectID) {
      closePipelineStream();
    }
  }, [projectID, query.data?.overall, streaming]);

  if (!projectID || query.isPending) return { status: "loading" };
  if (query.isError)
    return { status: "error", projectID: projectID ?? null };
  return { status: "ready", snapshot: query.data, projectID: projectID! };
}

/**
 * Retry a failed pass (or start the pipeline when idle). On a 202 the
 * cached snapshot is patched optimistically — target pass straight to
 * "running" — so the banner flips to its generating state immediately
 * instead of flashing back to idle until the next poll or SSE event lands.
 * Rejections surface the server's reason (e.g. 409 "retry unavailable
 * while … is still running") instead of a bare status code.
 */
export async function retryPipeline(
  projectID: string,
  pass?: string,
): Promise<void> {
  const res = await fetch(
    `/api/projects/${projectID}/change-stack/pipeline/retry`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ pass: pass ?? "" }),
    },
  );
  if (!res.ok) {
    let detail = `retry: ${res.status}`;
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) detail = body.error;
    } catch {
      // Non-JSON body: keep the status-code fallback.
    }
    throw new Error(detail);
  }
  queryClient.setQueryData<PipelineSnapshot>(keys.pipeline(projectID), (prev) =>
    prev
      ? {
          ...prev,
          overall: "running",
          passes: pass
            ? prev.passes.map((p) =>
                p.name === pass
                  ? {
                      ...p,
                      status: "running" as const,
                      startedAt: new Date().toISOString(),
                      durationMs: 0,
                      error: "",
                    }
                  : p,
              )
            : prev.passes,
        }
      : prev,
  );
}

/**
 * Gracefully stop the project's live pipeline run (or lone-pass retry):
 * the server cancels the run contexts, the harness process groups get
 * SIGTERM (SIGKILL after a 3s grace), and the affected passes fail with
 * the cancellation reason. 409 when nothing is running.
 */
export async function stopPipeline(projectID: string): Promise<void> {
  const res = await fetch(
    `/api/projects/${projectID}/change-stack/pipeline/stop`,
    { method: "POST" },
  );
  if (!res.ok) {
    let detail = `stop: ${res.status}`;
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) detail = body.error;
    } catch {
      // Non-JSON body: keep the status-code fallback.
    }
    throw new Error(detail);
  }
}

/** Short human duration matching the CLI ("12s", "3m41s"). */
export function formatDuration(ms: number): string {
  const s = Math.round(ms / 1000);
  if (s < 1) return `${ms}ms`;
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  const rest = s % 60;
  return rest === 0 ? `${m}m0s` : `${m}m${rest}s`;
}

/** Elapsed wall time of a pass: settled duration, or live age while running. */
export function passElapsed(pass: PipelinePass): number {
  if (pass.durationMs > 0) return pass.durationMs;
  if (pass.status === "running" && pass.startedAt) {
    return Date.now() - new Date(pass.startedAt).getTime();
  }
  return 0;
}
