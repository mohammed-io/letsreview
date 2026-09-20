import { useSyncExternalStore } from "react";
import type { Stack } from "../types";
import { setDefaultProjectID } from "../types";
import { invalidateLayers } from "./layer-api";

/**
 * Stack data without useEffect: the first consumer kicks a fetch of the
 * project's change-stack overview; every consumer re-renders via the external
 * store when it lands. A 2s revision poll (same cadence as the old live-diff
 * UI) reloads the stack and invalidates per-layer caches when the working
 * tree changes. If the API is unreachable (static preview), we fall back to
 * the bundled demo stack in public/demo.json so pages still render.
 */

export type StackEntry =
  | { status: "loading" }
  | { status: "ready"; stack: Stack; source: "server" | "demo" }
  | { status: "error" };

export type ApiMode = "pending" | "server" | "demo";

interface State {
  entry: StackEntry;
  mode: ApiMode;
  revision: string | null;
}

let state: State = { entry: { status: "loading" }, mode: "pending", revision: null };
const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

function patch(next: Partial<State>) {
  state = { ...state, ...next };
  emit();
}

// ---------- project resolution ----------

let projectIDPromise: Promise<string | null> | null = null;

/** Project ID embedded in the current hash route, if any. */
export function projectIDFromHash(): string | null {
  const m = window.location.hash.match(/^#\/project\/([^/?]+)/);
  return m ? m[1] : null;
}

/**
 * The project this browser reviews, in priority order: the hash route's
 * project ID (shareable URLs), the ?project= query param the CLI prints, and
 * finally the server's default project. Null means no server — demo mode.
 */
export function getProjectID(): Promise<string | null> {
  const fromHash = projectIDFromHash();
  if (fromHash) return Promise.resolve(fromHash);
  if (!projectIDPromise) {
    projectIDPromise = (async () => {
      try {
        const fromQuery = new URLSearchParams(window.location.search).get("project");
        if (fromQuery) {
          setDefaultProjectID(fromQuery);
          return fromQuery;
        }
        const res = await fetch("/api/health");
        if (!res.ok) throw new Error(String(res.status));
        const json = (await res.json()) as { projectID?: string };
        const id = json.projectID ?? null;
        if (id) setDefaultProjectID(id);
        return id;
      } catch {
        return null;
      }
    })();
  }
  return projectIDPromise;
}

// ---------- fetching ----------

async function fetchDemo(): Promise<Stack> {
  const res = await fetch(`${import.meta.env.BASE_URL}demo.json`);
  if (!res.ok) throw new Error(`demo.json: ${res.status}`);
  return (await res.json()) as Stack;
}

async function fetchStack(projectID: string): Promise<Stack> {
  const res = await fetch(`/api/projects/${projectID}/change-stack/overview`);
  if (!res.ok) throw new Error(`overview: ${res.status}`);
  return (await res.json()) as Stack;
}

async function load() {
  patch({ entry: state.entry.status === "ready" ? state.entry : { status: "loading" } });
  const projectID = await getProjectID();
  if (projectID) {
    try {
      const stack = await fetchStack(projectID);
      patch({ entry: { status: "ready", stack, source: "server" }, mode: "server" });
      return;
    } catch {
      // fall through to demo
    }
  }
  try {
    const stack = await fetchDemo();
    patch({ entry: { status: "ready", stack, source: "demo" }, mode: "demo" });
  } catch {
    patch({ entry: { status: "error" }, mode: projectID ? "server" : "demo" });
  }
}

// Kick the first load at module import — before any consumer renders, and it
// is idempotent (in-flight guard below).
let loadStarted = false;
function ensureLoad() {
  if (loadStarted) return;
  loadStarted = true;
  void load();
}
ensureLoad();

// ---------- revision polling ----------

const POLL_MS = 2000;
let pollTimer: ReturnType<typeof setInterval> | null = null;

function startPolling() {
  if (pollTimer) return;
  pollTimer = setInterval(() => {
    if (state.mode !== "server") return;
    void (async () => {
      try {
        const projectID = await getProjectID();
        if (!projectID) return;
        const res = await fetch(`/api/projects/${projectID}/change-stack/revision`);
        if (!res.ok) return;
        const json = (await res.json()) as { revision?: string };
        if (json.revision && json.revision !== state.revision) {
          const previous = state.revision;
          patch({ revision: json.revision });
          if (previous !== null) {
            // Only force a reload once a baseline revision exists; the very
            // first poll just records it.
            invalidateLayers();
            await load();
          }
        }
      } catch {
        // server temporarily unreachable — keep the current stack
      }
    })();
  }, POLL_MS);
}

// ---------- store hook ----------

export function useStack(): StackEntry {
  ensureLoad();
  startPolling();
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => state,
    () => state,
  ).entry;
}

/** "server" once the API answered, "demo" in static preview. */
export function useApiMode(): ApiMode {
  ensureLoad();
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => state.mode,
    () => state.mode,
  );
}

/** Force a stack reload (e.g. after submitting a review). */
export function refreshStack() {
  void load();
}
