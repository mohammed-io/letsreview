import { useSyncExternalStore } from "react";

// Tiny external store for cross-component UI state — no context, no effects.
export interface UiState {
  sidebarOpen: boolean;
  sidebarWidth: number;
  searchOpen: boolean;
  detailRailOpen: boolean; // right "review details" rail on overview
  layerView: "files" | "diagrams";
  viewedFiles: Record<string, boolean>;
}

let state: UiState = {
  sidebarOpen: true,
  sidebarWidth: 260,
  searchOpen: false,
  detailRailOpen: false,
  layerView: "files",
  viewedFiles: {},
};

const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

export function setUi(patch: Partial<UiState>) {
  state = { ...state, ...patch };
  emit();
}

export function toggleViewed(path: string) {
  state = {
    ...state,
    viewedFiles: { ...state.viewedFiles, [path]: !state.viewedFiles[path] },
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
