import { useSyncExternalStore } from "react";
import { parseHash, type Route } from "./types";

function subscribe(cb: () => void) {
  window.addEventListener("hashchange", cb);
  return () => window.removeEventListener("hashchange", cb);
}

function getSnapshot(): string {
  // An empty hash routes to the default project's overview.
  return window.location.hash;
}

/** Reactive hash route — subscribes via useSyncExternalStore (no React effects). */
export function useRoute(): Route {
  const hash = useSyncExternalStore(subscribe, getSnapshot, getSnapshot);
  return parseHash(hash);
}

export function navigate(hash: string) {
  if (window.location.hash === hash) return;
  window.location.hash = hash;
}
