import { QueryClient } from "@tanstack/react-query";
import { useRoute } from "../router";

/**
 * Shared TanStack Query client. All server GETs go through this so
 * in-flight requests are deduplicated, results are cached by query key,
 * and polling is declarative (refetchInterval) instead of hand-rolled
 * setInterval + external-store invalidation.
 */
export const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      // The Go server is local; a failed fetch means "server gone", not a
      // blip worth hammering. Pollers use refetchInterval explicitly.
      retry: false,
      // Revision polling owns freshness for change-stack data; don't
      // refetch on every window focus.
      refetchOnWindowFocus: false,
      // Live diff data changes under us — never serve it past the poll.
      staleTime: 0,
    },
  },
});

/** Project ID embedded in the current hash route, if any. */
export function useProjectID(): string | null {
  const route = useRoute();
  return route.projectID ?? null;
}

/**
 * Query keys, centralized so mutations can invalidate exactly what they
 * touched (e.g. posting feedback invalidates ["feedback", project, session]).
 */
export const keys = {
  health: ["health"] as const,
  demo: ["demo"] as const,
  stack: (project: string) => ["stack", project] as const,
  revision: (project: string) => ["revision", project] as const,
  layer: (project: string, id: number) => ["layer", project, id] as const,
  files: (project: string) => ["files", project] as const,
  file: (project: string, path: string) => ["file", project, path] as const,
  projects: ["projects"] as const,
  progress: (project: string) => ["progress", project] as const,
  pipeline: (project: string) => ["pipeline", project] as const,
  passLog: (project: string, pass: string) =>
    ["pass-log", project, pass] as const,
  passInputs: (project: string, pass: string) =>
    ["pass-inputs", project, pass] as const,
  sessions: (project: string) => ["sessions", project] as const,
  feedback: (project: string, session: string) =>
    ["feedback", project, session] as const,
  applied: (project: string, session: string) =>
    ["feedback-applied", project, session] as const,
  staleness: (project: string, session: string) =>
    ["staleness", project, session] as const,
  reviews: (project: string) => ["reviews", project] as const,
};
