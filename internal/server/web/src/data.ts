import type { Layer, Stack } from "./types";

/**
 * Demo data accessor. The bundled demo stack (public/demo.json) is generated
 * by `go run ./scripts/build-demo` from the same Go builder the server uses,
 * so offline preview renders exactly what a live server renders. It is only
 * fetched when the API is unreachable (see lib/api.ts and lib/layer-api.ts).
 */

let demoPromise: Promise<Stack> | null = null;

export function getDemo(): Promise<Stack> {
  if (!demoPromise) {
    demoPromise = (async () => {
      const res = await fetch(`${import.meta.env.BASE_URL}demo.json`);
      if (!res.ok) throw new Error(`demo.json: ${res.status}`);
      return (await res.json()) as Stack;
    })();
  }
  return demoPromise;
}

/** Layer with full diff sections from the bundled demo stack. */
export async function getDemoLayer(id: number): Promise<Layer | undefined> {
  const stack = await getDemo();
  return stack.layers.find((l) => l.id === id);
}
