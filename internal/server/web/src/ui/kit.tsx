import type { ReactNode } from "react";
import { registerOutsideClick } from "../lib/outside";
import { useRef } from "react";
import { bus } from "../lib/bus";

// ---------- dots / chips / badges ----------
export function Dot({ color, label }: { color: string; label?: string }) {
  return (
    <span
      title={label}
      className="inline-block h-[7px] w-[7px] shrink-0 rounded-full"
      style={{ background: color }}
    />
  );
}

export function Chip({
  children,
  tone = "neutral",
  className = "",
}: {
  children: ReactNode;
  tone?: "neutral" | "green" | "red" | "orange" | "yellow" | "blue" | "purple";
  className?: string;
}) {
  const tones: Record<string, string> = {
    neutral: "bg-ink-700 text-txt-mid border-ink-500",
    green: "bg-acc-greenDim text-acc-green border-acc-green/30",
    red: "bg-crit/10 text-crit border-crit/40",
    orange: "bg-major/10 text-major border-major/40",
    yellow: "bg-minor/10 text-minor border-minor/40",
    blue: "bg-acc-blue/10 text-acc-blue border-acc-blue/30",
    purple: "bg-purple-400/10 text-purple-300 border-purple-400/30",
  };
  return (
    <span
      className={`inline-flex items-center gap-1 whitespace-nowrap rounded border px-1.5 py-px text-2xs font-medium ${tones[tone]} ${className}`}
    >
      {children}
    </span>
  );
}

export function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="rounded border border-ink-500 bg-ink-750 px-1.5 py-0.5 font-mono text-2xs text-txt-lo">
      {children}
    </kbd>
  );
}

// ---------- tooltip (CSS-driven) ----------
export function Tip({
  label,
  children,
  side = "bottom",
}: {
  label: string;
  children: ReactNode;
  side?: "top" | "bottom";
}) {
  const pos =
    side === "bottom"
      ? "top-full mt-1.5 left-1/2 -translate-x-1/2"
      : "bottom-full mb-1.5 left-1/2 -translate-x-1/2";
  return (
    <span className="group/tip relative inline-flex">
      {children}
      <span
        role="tooltip"
        className={`pointer-events-none absolute z-[80] hidden whitespace-nowrap rounded-md border border-ink-500 bg-ink-750 px-2 py-1 text-2xs text-txt-mid shadow-pop group-hover/tip:block ${pos}`}
      >
        {label}
      </span>
    </span>
  );
}

// ---------- icon button ----------
export function IconBtn({
  children,
  label,
  onClick,
  active,
  side = "bottom",
  className = "",
}: {
  children: ReactNode;
  label: string;
  onClick?: () => void;
  active?: boolean;
  side?: "top" | "bottom";
  className?: string;
}) {
  return (
    <Tip label={label} side={side}>
      <button
        onClick={onClick}
        aria-label={label}
        className={`focus-ring inline-flex h-7 w-7 items-center justify-center rounded-md border text-txt-lo transition-colors hover:bg-ink-700 hover:text-txt-hi ${
          active
            ? "border-ink-500 bg-ink-700 text-txt-hi"
            : "border-transparent"
        } ${className}`}
      >
        {children}
      </button>
    </Tip>
  );
}

// ---------- popover ----------
export function Popover({
  button,
  children,
  align = "left",
  width = 280,
}: {
  button: (open: boolean, toggle: () => void) => ReactNode;
  children: (close: () => void) => ReactNode;
  align?: "left" | "right";
  width?: number;
}) {
  const ref = useRef<HTMLDivElement | null>(null);
  const openRef = useRef<HTMLDivElement>(null);
  const toggle = () => {
    const el = openRef.current;
    if (!el) return;
    el.dataset.open = el.dataset.open === "true" ? "false" : "true";
  };
  const close = () => {
    const el = openRef.current;
    if (el) el.dataset.open = "false";
  };
  const isOpen = () => openRef.current?.dataset.open === "true";
  return (
    <div
      ref={(el) => {
        ref.current = el;
        // Re-running on re-render (route/store changes) closes stale popovers.
        if (el) {
          registerOutsideClick(el, close);
          const panel = openRef.current;
          if (panel && el.dataset.mounted === "1") panel.dataset.open = "false";
          el.dataset.mounted = "1";
        }
      }}
      className="relative"
    >
      {button(isOpen(), toggle)}
      <div
        ref={openRef}
        data-open="false"
        style={{ width }}
        className={`invisible absolute top-full z-[70] mt-1.5 origin-top rounded-xl border border-ink-500 bg-ink-800 p-1 opacity-0 shadow-pop transition-all data-[open=true]:visible data-[open=true]:animate-popIn data-[open=true]:opacity-100 ${
          align === "right" ? "right-0" : "left-0"
        }`}
      >
        {children(close)}
      </div>
    </div>
  );
}

// ---------- section header ----------
export function SectionTitle({ children }: { children: ReactNode }) {
  return (
    <div className="px-2 pb-1 pt-3 text-2xs font-semibold uppercase tracking-wider text-txt-faint">
      {children}
    </div>
  );
}

// open search shortcut helper
export function openSearch() {
  bus.emit("open-search");
}
