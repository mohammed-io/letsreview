import { useSyncExternalStore } from "react";
import { bus } from "./bus";

/**
 * Outside-click detection without React effects.
 * A single document-level pointerdown listener is registered lazily the first
 * time any consumer mounts; consumers register their element refs in a set.
 */
const refs = new Set<HTMLElement>();
const callbacks = new Set<() => void>();
let attached = false;

function onPointerDown(e: PointerEvent) {
  const target = e.target as Node;
  for (const el of refs) {
    if (el && !el.contains(target)) {
      callbacks.forEach((cb) => cb());
    }
  }
}

function attach() {
  if (attached) return;
  document.addEventListener("pointerdown", onPointerDown, true);
  attached = true;
}

/** Register an element + callback fired when a pointerdown lands outside it. */
export function registerOutsideClick(el: HTMLElement | null, cb: () => void) {
  if (!el) return () => {};
  attach();
  refs.add(el);
  callbacks.add(cb);
  return () => {
    refs.delete(el);
    callbacks.delete(cb);
  };
}

/** Escape-key subscription, effect-free. */
const escCallbacks = new Set<() => void>();
let escAttached = false;

function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") escCallbacks.forEach((cb) => cb());
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
    e.preventDefault();
    bus.emit("open-search");
  }
}

export function useEscape(cb: () => void) {
  return useSyncExternalStore(
    (notify) => {
      if (!escAttached) {
        document.addEventListener("keydown", onKey);
        escAttached = true;
      }
      escCallbacks.add(cb);
      // re-notify on keydown is handled by components via store; keep simple:
      void notify;
      return () => escCallbacks.delete(cb);
    },
    () => escCallbacks.size,
    () => escCallbacks.size,
  );
}
