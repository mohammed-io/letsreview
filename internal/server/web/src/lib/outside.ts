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

