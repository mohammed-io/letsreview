import { useSyncExternalStore } from "react";
import type { Layer } from "../types";
import { getProjectID } from "./api";
import { getDemoLayer } from "../data";

/**
 * Server-backed layer loading without useEffect. LayerPage calls useLayer(id);
 * the first call for an id starts a fetch of the project's
 * /api/projects/:id/change-stack/layers/:layerId (full layer including diff
 * sections, served from the server's revision-keyed cache) and every consumer
 * re-renders via the external store when it lands. If the API is unavailable
 * (static export / offline preview), we fall back to the bundled demo stack so
 * the page still renders.
 */
export type LayerEntry =
  | { status: "loading" }
  | { status: "ready"; layer: Layer }
  | { status: "error" };

const cache = new Map<number, LayerEntry>();
const inflight = new Set<number>();
const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

async function load(id: number) {
  inflight.add(id);
  cache.set(id, { status: "loading" });
  emit();
  try {
    const projectID = await getProjectID();
    if (!projectID) throw new Error("no server");
    const res = await fetch(`/api/projects/${projectID}/change-stack/layers/${id}`);
    if (!res.ok) throw new Error(String(res.status));
    const json = (await res.json()) as { layer?: Layer };
    if (!json.layer) throw new Error("empty");
    cache.set(id, { status: "ready", layer: json.layer });
  } catch {
    const layer = await getDemoLayer(id);
    cache.set(id, layer ? { status: "ready", layer } : { status: "error" });
  }
  inflight.delete(id);
  emit();
}

export function useLayer(id: number): LayerEntry {
  // Kick the fetch during render — idempotent (guarded by inflight), and the
  // store subscription below re-renders consumers when the response lands.
  if (!cache.has(id) && !inflight.has(id)) void load(id);
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => cache.get(id) ?? { status: "loading" },
    () => cache.get(id) ?? { status: "loading" },
  );
}

/** Drop every cached layer — the server reported a new diff revision. */
export function invalidateLayers() {
  cache.clear();
  emit();
}
