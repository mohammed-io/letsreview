import { useRef, useState } from "react";
import { registerOutsideClick } from "../../lib/outside";
import type { LayerFile } from "../../types";
import { IconChevronDown, IconChevronLeft, IconChevronRight, IconFile } from "../../ui/icons";

const navBtn =
  "flex h-full w-7 items-center justify-center text-txt-lo transition-colors hover:bg-ink-700 hover:text-txt-hi disabled:pointer-events-none disabled:opacity-40";

/** ‹ File i of n › pager with a file-jump dropdown. */
export function FilePager({
  files,
  index,
  onPick,
}: {
  files: LayerFile[];
  index: number;
  onPick: (i: number) => void;
}) {
  const [open, setOpen] = useState(false);
  const count = files.length;

  return (
    <div
      ref={(el) => {
        if (el) registerOutsideClick(el, () => setOpen(false));
      }}
      className="relative shrink-0"
    >
      <div className="flex h-8 items-center rounded-lg border border-ink-600">
        <button
          type="button"
          aria-label="Previous file"
          className={`${navBtn} rounded-l-lg`}
          disabled={index <= 0}
          onClick={() => onPick(index - 1)}
        >
          <IconChevronLeft size={14} />
        </button>
        <button
          type="button"
          title="Jump to file"
          className="flex h-full items-center gap-1 whitespace-nowrap px-3 text-sm text-txt-mid transition-colors hover:text-txt-hi"
          onClick={() => setOpen((o) => !o)}
        >
          File {index + 1} of {count}
          <IconChevronDown className="h-3.5 w-3.5 shrink-0" />
        </button>
        <button
          type="button"
          aria-label="Next file"
          className={`${navBtn} rounded-r-lg`}
          disabled={index >= count - 1}
          onClick={() => onPick(index + 1)}
        >
          <IconChevronRight size={14} />
        </button>
      </div>

      {open && (
        <div className="absolute left-0 top-full z-50 mt-2 max-h-[420px] w-[380px] overflow-auto rounded-xl border border-ink-500 bg-ink-800 py-1 shadow-pop">
          {files.map((f, i) => (
            <button
              key={`${f.path}-${i}`}
              type="button"
              className={`flex w-full items-center gap-2 px-3 py-1.5 text-left ${
                i === index ? "bg-ink-700" : "hover:bg-ink-700/60"
              }`}
              onClick={() => {
                onPick(i);
                setOpen(false);
              }}
            >
              <IconFile size={12} className="shrink-0 text-txt-faint" />
              <span className="min-w-0 flex-1 truncate font-mono text-xs text-txt-mid">
                {f.path}
              </span>
              <span className="shrink-0 font-mono text-2xs">
                {f.added > 0 && <span className="text-acc-green">+{f.added}</span>}
                {f.added > 0 && f.deleted > 0 && <span className="text-txt-faint">/</span>}
                {f.deleted > 0 && <span className="text-crit">−{f.deleted}</span>}
              </span>
            </button>
          ))}
        </div>
      )}
    </div>
  );
}
