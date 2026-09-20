import { useMemo, useRef, type RefObject } from "react";
import type { Layer } from "../../types";

// ---------- deterministic dot layout ----------
// Dots are laid out by cumulative logical row index so their vertical
// distribution mirrors the real diff flow: adds yellow, dels red, and
// big unmodified (collapsed / ctx-heavy) regions gray.

interface Dot {
  unit: number;
  color: string;
  left: number;
}

function computeDots(layer: Layer): { dots: Dot[]; total: number } {
  const dots: Dot[] = [];
  let unit = 0;
  layer.files.forEach((f, fi) => {
    const left = 5 + (fi % 3) * 2; // deterministic x jitter inside the 14px track
    unit += 1; // file header
    for (const sec of f.sections) {
      if (sec.type === "collapsed") {
        unit += 1;
        dots.push({ unit, color: "#6b6b74", left });
        continue;
      }
      for (const row of sec.rows) {
        unit += 1;
        if (row.type === "add") dots.push({ unit, color: "#e3b341", left });
        else if (row.type === "del") dots.push({ unit, color: "#f16a5f", left });
      }
    }
  });
  return { dots, total: Math.max(unit, 1) };
}

// ---------- minimap ----------

/**
 * Absolutely positioned vertical minimap. The viewport thumb is a plain DOM
 * node moved via pointer handlers and a scroll listener attached to the page's
 * scroll container — no effects, no state on scroll.
 */
export function Minimap({
  layer,
  scrollRef,
}: {
  layer: Layer;
  scrollRef: RefObject<HTMLDivElement | null>;
}) {
  const { dots, total } = useMemo(() => computeDots(layer), [layer]);
  const trackRef = useRef<HTMLDivElement | null>(null);
  const thumbRef = useRef<HTMLDivElement | null>(null);
  const dragRef = useRef<{ startY: number; startTop: number } | null>(null);

  const clampTop = (top: number): number => {
    const track = trackRef.current;
    const thumb = thumbRef.current;
    if (!track || !thumb) return 0;
    const maxTop = Math.max(0, track.clientHeight - thumb.offsetHeight);
    return Math.min(maxTop, Math.max(0, top));
  };

  const applyTop = (top: number) => {
    const thumb = thumbRef.current;
    const sc = scrollRef.current;
    if (!thumb || !sc) return;
    thumb.style.top = `${top}px`;
    const track = trackRef.current;
    if (!track) return;
    const maxTop = Math.max(0, track.clientHeight - thumb.offsetHeight);
    const maxScroll = sc.scrollHeight - sc.clientHeight;
    sc.scrollTop = maxTop > 0 ? (top / maxTop) * maxScroll : 0;
  };

  const sync = () => {
    const sc = scrollRef.current;
    const track = trackRef.current;
    const thumb = thumbRef.current;
    if (!sc || !track || !thumb) return;
    const maxScroll = sc.scrollHeight - sc.clientHeight;
    const p = maxScroll > 0 ? sc.scrollTop / maxScroll : 0;
    thumb.style.top = `${p * Math.max(0, track.clientHeight - thumb.offsetHeight)}px`;
  };

  return (
    <div
      ref={(el) => {
        trackRef.current = el;
        const sc = scrollRef.current;
        if (el && sc) {
          // Listener lives on the container element itself, so both are
          // garbage-collected together — no global leak.
          sc.addEventListener("scroll", sync, { passive: true });
          sync();
        }
      }}
      className="absolute bottom-0 right-0 top-0 z-40 w-[14px] border-l border-ink-700 bg-ink-900"
      onPointerDown={(e) => {
        // jump: center the thumb under the pointer
        const track = trackRef.current;
        const thumb = thumbRef.current;
        if (!track || !thumb) return;
        const rect = track.getBoundingClientRect();
        applyTop(clampTop(e.clientY - rect.top - thumb.offsetHeight / 2));
      }}
    >
      {dots.map((d, i) => (
        <span
          key={i}
          className="absolute h-1 w-1 rounded-full"
          style={{ top: `${(d.unit / total) * 100}%`, left: d.left, background: d.color }}
        />
      ))}
      <div
        ref={thumbRef}
        className="absolute left-0 top-0 h-[80px] w-full cursor-grab rounded bg-white/10 active:cursor-grabbing"
        onPointerDown={(e) => {
          e.stopPropagation();
          e.currentTarget.setPointerCapture(e.pointerId);
          dragRef.current = { startY: e.clientY, startTop: e.currentTarget.offsetTop };
        }}
        onPointerMove={(e) => {
          const d = dragRef.current;
          if (!d) return;
          applyTop(clampTop(d.startTop + (e.clientY - d.startY)));
        }}
        onPointerUp={(e) => {
          dragRef.current = null;
          e.currentTarget.releasePointerCapture(e.pointerId);
        }}
        onLostPointerCapture={() => {
          dragRef.current = null;
        }}
      />
    </div>
  );
}
