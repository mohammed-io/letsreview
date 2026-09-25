import { useQuery } from "@tanstack/react-query";
import { keys, queryClient, useProjectID } from "./query";

/**
 * Live pipeline snapshot for the current project (polls every 2s).
 *
 * TanStack Query owns the polling: the snapshot is cached by project and
 * refetched on an interval, replacing the hand-rolled external store +
 * setInterval. Retries start (or resume) the pipeline via retryPipeline,
 * which invalidates this query so the fresh state lands immediately.
 */
import type { PipelineSnapshot } from "../types";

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

/** Live pipeline snapshot for the current project (polls every 2s). */
export function usePipeline(): PipelineEntry {
  const projectID = useProjectID();
  const query = useQuery({
    queryKey: projectID
      ? keys.pipeline(projectID)
      : (["pipeline", "none"] as const),
    enabled: !!projectID,
    refetchInterval: 2000,
    queryFn: () => fetchPipeline(projectID!),
  });
  if (!projectID || query.isPending) return { status: "loading" };
  if (query.isError)
    return { status: "error", projectID: projectID ?? null };
  return { status: "ready", snapshot: query.data, projectID: projectID! };
}

/** Retry a failed pass (or start the pipeline when idle). */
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
  if (!res.ok) throw new Error(`retry: ${res.status}`);
  await queryClient.invalidateQueries({
    queryKey: keys.pipeline(projectID),
  });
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
