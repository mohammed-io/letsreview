import { useSyncExternalStore } from "react";

// Tiny external store for cross-component UI state — no context, no effects.
export interface UiState {
  sidebarOpen: boolean;
  sidebarWidth: number;
  searchOpen: boolean;
  detailRailOpen: boolean; // right "review details" rail on overview
  summariesRailOpen: boolean; // right summaries/comments rail on layer + files views
  layerView: "files" | "diagrams";
  /** Canvas diff layout: unified rows or side-by-side columns (QALAMIO-51). */
  diffView: "unified" | "split";
  viewedFiles: Record<string, boolean>;
  /** Collapsed file cards, so the keyboard (h/l) can collapse/expand them. */
  collapsedFiles: Record<string, boolean>;
}

/** diffView survives reloads (QALAMIO-51 acceptance) via sessionStorage. */
const DIFF_VIEW_KEY = "lr.diffView";

function initialDiffView(): "unified" | "split" {
  try {
    return sessionStorage.getItem(DIFF_VIEW_KEY) === "split" ? "split" : "unified";
  } catch {
    return "unified";
  }
}

let state: UiState = {
  sidebarOpen: true,
  sidebarWidth: 260,
  searchOpen: false,
  detailRailOpen: false,
  summariesRailOpen: true,
  layerView: "files",
  diffView: initialDiffView(),
  viewedFiles: {},
  collapsedFiles: {},
};

const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

export function setUi(patch: Partial<UiState>) {
  state = { ...state, ...patch };
  if (patch.diffView) {
    try {
      sessionStorage.setItem(DIFF_VIEW_KEY, patch.diffView);
    } catch {
      // storage unavailable (private mode): in-memory only
    }
  }
  emit();
}

export function toggleViewed(path: string) {
  state = {
    ...state,
    viewedFiles: { ...state.viewedFiles, [path]: !state.viewedFiles[path] },
  };
  emit();
}

export function setFileCollapsed(path: string, collapsed: boolean) {
  if (!!state.collapsedFiles[path] === collapsed) return;
  state = {
    ...state,
    collapsedFiles: { ...state.collapsedFiles, [path]: collapsed },
  };
  emit();
}

export function useUi(): UiState {
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    () => state,
    () => state,
  );
}
