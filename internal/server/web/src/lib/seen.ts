import { useSyncExternalStore } from "react";

// Per-summary seen state, shared by the inline file-card lists and the
// summaries rail so both always agree. Tab-local sessionStorage, like the
// rest of the browser-only review state: keys are file path + index within
// that file's hunkSummaries array, so reordered model output can't
// misattribute seen flags.

const SEEN_KEY = "letsreview:seen-summaries";

function load(): Record<string, boolean> {
  try {
    return JSON.parse(sessionStorage.getItem(SEEN_KEY) ?? "{}") as Record<
      string,
      boolean
    >;
  } catch {
    return {};
  }
}

let state: Record<string, boolean> = load();
const listeners = new Set<() => void>();

function save() {
  try {
    sessionStorage.setItem(SEEN_KEY, JSON.stringify(state));
  } catch {
    // Storage full or unavailable — seen state just stays in memory.
  }
}

function emit() {
  for (const l of listeners) l();
}

export function summaryKey(filePath: string, index: number): string {
  return `${filePath}#${index}`;
}

export function useSeen(): Record<string, boolean> {
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => state,
    () => state,
  );
}

export function setSeen(key: string, value: boolean) {
  if (value) {
    state = { ...state, [key]: true };
  } else {
    if (!(key in state)) return;
    const next = { ...state };
    delete next[key];
    state = next;
  }
  save();
  emit();
}

export function resetSeen(keys: string[]) {
  const next = { ...state };
  let changed = false;
  for (const k of keys) {
    if (k in next) {
      delete next[k];
      changed = true;
    }
  }
  if (!changed) return;
  state = next;
  save();
  emit();
}
