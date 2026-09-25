import { useQuery } from "@tanstack/react-query";
import type { Layer, LayerFile } from "../types";
import { getProjectID } from "./api";
import { getDemo, getDemoLayer } from "../data";
import { keys, queryClient, useProjectID } from "./query";

/** Every changed file across all layers — flat, path-sorted, layer-attributed. */
export function allChangedFiles(
  layers: Layer[],
): Array<LayerFile & { layerTitle: string }> {
  return layers
    .flatMap((l) => l.files.map((f) => ({ ...f, layerTitle: l.title })))
    .sort((a, b) => a.path.localeCompare(b.path));
}

/**
 * Server-backed layer loading via TanStack Query. LayerPage calls useLayer(id);
 * the layer (full diff sections included) is cached by project+id and
 * invalidated only when the revision poll reports a new diff — no manual
 * caches, no fetch-during-render. Offline, we fall back to the bundled demo
 * stack so the page still renders.
 */
export type LayerEntry =
  | { status: "loading" }
  | { status: "ready"; layer: Layer }
  | { status: "error" };

export function useLayer(id: number): LayerEntry {
  const projectID = useProjectID();
  const query = useQuery({
    queryKey: projectID
      ? keys.layer(projectID, id)
      : (["layer", "demo", id] as const),
    staleTime: Infinity,
    queryFn: async (): Promise<Layer> => {
      const pid = projectID ?? (await getProjectID());
      if (pid) {
        try {
          const res = await fetch(
            `/api/projects/${pid}/change-stack/layers/${id}`,
          );
          if (!res.ok) throw new Error(String(res.status));
          const json = (await res.json()) as { layer?: Layer };
          if (!json.layer) throw new Error("empty");
          return json.layer;
        } catch {
          // fall through to demo
        }
      }
      const layer = await getDemoLayer(id);
      if (!layer) throw new Error("missing demo layer");
      return layer;
    },
  });
  if (query.isPending) return { status: "loading" };
  if (query.isError) return { status: "error" };
  return { status: "ready", layer: query.data };
}

/** Drop every cached layer — kept for callers; the revision poll in
 * lib/api.ts is the only invalidator now. */
export function invalidateLayers() {
  void queryClient.invalidateQueries({ queryKey: ["layer"] });
}

// ---------- single-file loading (layer-independent files view) ----------

export type FileEntry =
  | { status: "loading" }
  | { status: "ready"; file: LayerFile }
  | { status: "error" };

/** One file's full diff, fetched on selection — no layer scoping. */
export function useStackFile(path?: string): FileEntry {
  const projectID = useProjectID();
  const query = useQuery({
    queryKey:
      projectID && path
        ? keys.file(projectID, path)
        : (["file", "none"] as const),
    enabled: !!projectID && !!path,
    staleTime: Infinity,
    queryFn: async (): Promise<LayerFile> => {
      const pid = projectID ?? (await getProjectID());
      if (!pid) throw new Error("no server");
      try {
        const encoded = path!.split("/").map(encodeURIComponent).join("/");
        const res = await fetch(
          `/api/projects/${pid}/change-stack/files/${encoded}`,
        );
        if (!res.ok) throw new Error(String(res.status));
        const json = (await res.json()) as { file?: LayerFile };
        if (!json.file) throw new Error("empty");
        return json.file;
      } catch {
        // Offline preview: the demo stack is summarized (no sections), but
        // the file card still renders its metadata.
        const stack = await getDemo();
        for (const layer of stack.layers) {
          const found = layer.files.find((f) => f.path === path);
          if (found) return found;
        }
        throw new Error("missing demo file");
      }
    },
  });
  if (!path || query.isPending) return { status: "loading" };
  if (query.isError) return { status: "error" };
  return { status: "ready", file: query.data };
}

/** Drop every cached file diff — kept for callers; the revision poll in
 * lib/api.ts is the only invalidator now. */
export function invalidateStackFiles() {
  void queryClient.invalidateQueries({ queryKey: ["file"] });
  void queryClient.invalidateQueries({ queryKey: ["files"] });
}

// ---------- bulk file loading (files view: one request, all diffs) ----------

export type FilesEntry =
  | { status: "loading" }
  | { status: "ready"; files: LayerFile[] }
  | { status: "error" };

/**
 * Every changed file WITH its full diff, fetched once — never per file.
 * Pass enabled=false to subscribe without fetching (cards that already
 * carry a diff must not trigger the bulk load from a layer page).
 */
export function useStackFiles(enabled = true): FilesEntry {
  const projectID = useProjectID();
  const query = useQuery({
    queryKey: projectID ? keys.files(projectID) : (["files", "none"] as const),
    enabled: !!projectID && enabled,
    staleTime: Infinity,
    queryFn: async (): Promise<LayerFile[]> => {
      const pid = projectID ?? (await getProjectID());
      if (!pid) throw new Error("no server");
      const res = await fetch(`/api/projects/${pid}/change-stack/files`);
      if (!res.ok) throw new Error(String(res.status));
      const json = (await res.json()) as { files?: LayerFile[] };
      if (!json.files) throw new Error("empty");
      return json.files;
    },
  });
  if (!enabled || query.isPending) return { status: "loading" };
  if (query.isError) return { status: "error" };
  return { status: "ready", files: query.data };
}
