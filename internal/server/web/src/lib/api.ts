import { useQuery } from "@tanstack/react-query";
import type { Stack } from "../types";
import { projectsHash } from "../types";
import { navigate } from "../router";
import { keys, queryClient, useProjectID } from "./query";

/**
 * Change-stack data via TanStack Query. The overview is cached by project;
 * a lightweight revision query polls every 2s and invalidates the stack
 * (plus per-layer/file caches) only when the revision actually changes —
 * so a full-page refresh loads once instead of flashing through a forced
 * reload. If the API is unreachable (static preview), the query falls back
 * to the bundled demo stack in public/demo.json.
 */

export type StackEntry =
  | { status: "loading" }
  | { status: "ready"; stack: Stack; source: "server" | "demo" }
  | { status: "error" };

export type ApiMode = "pending" | "server" | "demo";

// ---------- project resolution ----------

/** Project ID embedded in the current hash route, if any. */
export function projectIDFromHash(): string | null {
  const m = window.location.hash.match(/^#\/project\/([^/?]+)/);
  return m ? m[1] : null;
}

/**
 * The project this browser reviews: the hash route's project ID, or null.
 * There is no default project — a null answer means "no project selected"
 * (the projects list) or static demo preview. Hash-only by design: query
 * params and server defaults were how the wrong-project bug happened.
 */
export function getProjectID(): Promise<string | null> {
  return Promise.resolve(projectIDFromHash());
}

let serverProbe: Promise<boolean> | null = null;

/**
 * Whether a letsreview server answers at all. Only used to decide between
 * the projects list (server, no project in the URL) and the bundled demo
 * preview (no server).
 */
export function probeServer(): Promise<boolean> {
  if (!serverProbe) {
    serverProbe = (async () => {
      try {
        const res = await fetch("/api/health");
        return res.ok;
      } catch {
        return false;
      }
    })();
  }
  return serverProbe;
}

// ---------- fetching ----------

async function fetchDemo(): Promise<Stack> {
  const res = await fetch(`${import.meta.env.BASE_URL}demo.json`);
  if (!res.ok) throw new Error(`demo.json: ${res.status}`);
  return (await res.json()) as Stack;
}

async function fetchStack(projectID: string): Promise<Stack> {
  const res = await fetch(`/api/projects/${projectID}/change-stack/overview`);
  if (res.status === 404) {
    // The project was closed or expired under us — back to the list.
    navigate(projectsHash());
  }
  if (!res.ok) throw new Error(`overview: ${res.status}`);
  return (await res.json()) as Stack;
}

async function fetchRevision(projectID: string): Promise<string | null> {
  const res = await fetch(`/api/projects/${projectID}/change-stack/revision`);
  if (!res.ok) throw new Error(`revision: ${res.status}`);
  const json = (await res.json()) as { revision?: string };
  return json.revision ?? null;
}

/**
 * Revision poll (2s, same cadence as the old live-diff UI). Compares against
 * the previously seen revision and invalidates the stack + per-layer/file
 * caches only on a real change — never on first load, so mounting never
 * flashes through a forced reload.
 */
function useRevisionSync(projectID: string | null, watching: boolean) {
  useQuery({
    queryKey: projectID ? keys.revision(projectID) : ["revision", "none"],
    enabled: !!projectID && watching,
    refetchInterval: 2000,
    // Revisions are cheap markers, not display data — keep polling even
    // when the tab regains focus mid-review.
    refetchOnWindowFocus: true,
    queryFn: async () => {
      const revision = await fetchRevision(projectID!);
      const prev = queryClient.getQueryData<string | null>(
        keys.revision(projectID!),
      );
      if (prev != null && revision != null && prev !== revision) {
        // The working tree (or pipeline outputs) moved: drop everything
        // derived from the old revision; active queries refetch once.
        void queryClient.invalidateQueries({
          queryKey: keys.stack(projectID!),
        });
        void queryClient.invalidateQueries({
          queryKey: ["layer", projectID!],
        });
        void queryClient.invalidateQueries({
          queryKey: keys.files(projectID!),
        });
        void queryClient.invalidateQueries({
          queryKey: ["file", projectID!],
        });
      }
      return revision;
    },
  });
}

// ---------- hooks ----------

export function useStack(): StackEntry {
  const projectID = useProjectID();
  const query = useQuery({
    // No project in the URL: the demo key serves static preview; with a
    // server running, App redirects to the projects list instead.
    queryKey: projectID ? keys.stack(projectID) : (["stack", "demo"] as const),
    // The overview is big; the revision poll owns freshness. Keep it
    // cached while mounted so tab switches don't refetch the world.
    staleTime: Infinity,
    queryFn: async (): Promise<{
      stack: Stack;
      source: "server" | "demo";
    }> => {
      if (projectID) {
        try {
          return { stack: await fetchStack(projectID), source: "server" };
        } catch {
          // Server unreachable — static/demo preview.
          return { stack: await fetchDemo(), source: "demo" };
        }
      }
      if (await probeServer()) throw new Error("no project selected");
      return { stack: await fetchDemo(), source: "demo" };
    },
  });
  // Watch for working-tree changes only once a live server stack is shown;
  // demo preview has no revision endpoint to poll.
  useRevisionSync(
    projectID,
    query.data?.source === "server" && !query.isError,
  );
  if (query.isPending) return { status: "loading" };
  if (query.isError) return { status: "error" };
  return {
    status: "ready",
    stack: query.data.stack,
    source: query.data.source,
  };
}

/** "server" once the API answered, "demo" in static preview. */
export function useApiMode(): ApiMode {
  const entry = useStack();
  if (entry.status === "ready") return entry.source;
  return entry.status === "loading" ? "pending" : "demo";
}

/** Force a stack reload (e.g. after submitting a review). */
export function refreshStack() {
  const projectID = projectIDFromHash();
  if (projectID) {
    void queryClient.invalidateQueries({
      queryKey: keys.stack(projectID),
    });
  }
}
