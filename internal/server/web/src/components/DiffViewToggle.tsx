import { setUi, useUi } from "../store";

/** Unified/Split canvas layout toggle (QALAMIO-51). Persisted in useUi —
 * the choice survives reloads via sessionStorage. */
export function DiffViewToggle() {
  const { diffView } = useUi();
  const btn = (active: boolean) =>
    `flex h-7 items-center rounded-md px-3 text-sm transition-colors ${
      active ? "bg-ink-600 text-txt-hi" : "text-txt-lo hover:text-txt-mid"
    }`;
  return (
    <div className="flex shrink-0 rounded-lg border border-ink-600 p-0.5" role="group" aria-label="Diff layout">
      <button
        type="button"
        className={btn(diffView === "unified")}
        onClick={() => setUi({ diffView: "unified" })}
      >
        Unified
      </button>
      <button
        type="button"
        className={btn(diffView === "split")}
        onClick={() => setUi({ diffView: "split" })}
      >
        Split
      </button>
    </div>
  );
}
