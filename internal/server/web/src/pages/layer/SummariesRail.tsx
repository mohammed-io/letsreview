import { useEffect, useMemo, useRef, useState } from "react";
import type { DiffSection, HunkSummary, LayerFile } from "../../types";
import { parseUnifiedDiff } from "../files/parseDiff";
import { unresolvedCount, useReview } from "../../lib/feedback";
import { resetSeen, summaryKey, useSeen } from "../../lib/seen";
import { navigate, useRoute } from "../../router";
import { routeToHash } from "../../types";
import { setUi, useUi } from "../../store";
import { Chip, IconBtn } from "../../ui/kit";
import {
  IconChevronDown,
  IconEye,
  IconPanel,
  IconRefresh,
} from "../../ui/icons";
import { scrollToCanvasLine } from "../../components/canvas/DiffCanvas";
import { SummaryItem } from "./DiffViewer";

type RailTab = "summaries" | "comments";
type SevFilter = "all" | "high" | "medium" | "low";

interface RailEntry {
  file: LayerFile;
  summary: HunkSummary;
  index: number;
}

// ---------- summaries rail ----------
//
// Right-hand rail for the layer + files views, inspired by the review
// tooling screenshot: Summaries / Comments tabs, a seen-progress counter,
// severity filter pills, per-file groups, and per-summary seen toggles
// plus Comment shortcuts. Seen state is shared with the inline file-card
// lists through lib/seen, so both always agree.

export default function SummariesRail({
  files,
  activeIndex,
}: {
  files: LayerFile[];
  /** Topmost visible file card in the diff — drives the scroll sync. */
  activeIndex?: number | null;
}) {
  const { summariesRailOpen } = useUi();
  const [tab, setTab] = useState<RailTab>("summaries");
  const [filter, setFilter] = useState<SevFilter>("all");
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const seen = useSeen();
  const review = useReview();
  const route = useRoute();
  const listRef = useRef<HTMLDivElement | null>(null);

  // Scroll-sync (diff → rail): keep the active file's section pinned in
  // view. Instant scroll — smooth here fights the user's own scrolling.
  useEffect(() => {
    if (tab !== "summaries" || activeIndex == null || !listRef.current) return;
    const container = listRef.current;
    const section = container.querySelector<HTMLElement>(
      `[data-lr-summary-index="${activeIndex}"]`,
    );
    if (!section) return;
    const target = section.offsetTop - 4;
    if (Math.abs(container.scrollTop - target) > 8) {
      container.scrollTop = target;
    }
  }, [activeIndex, tab]);

  /** Rail → diff: smooth-scroll the diff to this file's card. */
  const scrollToCard = (file: LayerFile) => {
    const index = files.indexOf(file);
    if (index < 0) return;
    document
      .querySelector(`[data-lr-file-index="${index}"]`)
      ?.scrollIntoView({ behavior: "smooth", block: "start" });
  };

  const entries = useMemo<RailEntry[]>(() => {
    const out: RailEntry[] = [];
    for (const file of files) {
      (file.hunkSummaries ?? []).forEach((summary, index) => {
        out.push({ file, summary, index });
      });
    }
    return out;
  }, [files]);

  const counts = useMemo(() => {
    const c: Record<string, number> = { high: 0, medium: 0, low: 0 };
    for (const e of entries) c[e.summary.severity] = (c[e.summary.severity] ?? 0) + 1;
    return c;
  }, [entries]);

  const seenCount = useMemo(
    () => entries.filter((e) => seen[summaryKey(e.file.path, e.index)]).length,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [entries, seen],
  );

  const shown =
    filter === "all"
      ? entries
      : entries.filter((e) => e.summary.severity === filter);

  // Per-file sections for comment anchoring: parsed for every file that
  // actually carries summaries (empty diffs parse to no rows).
  const sectionsByFile = useMemo(() => {
    const map = new Map<string, DiffSection[]>();
    for (const file of files) {
      if ((file.hunkSummaries ?? []).length > 0) {
        map.set(file.path, parseUnifiedDiff(file.diff ?? ""));
      }
    }
    return map;
  }, [files]);

  const canComment = review.status === "ready";
  const feedback = review.feedback;
  const unresolved = unresolvedCount(feedback);

  const toggleCollapse = (key: string) =>
    setCollapsed((prev) => ({ ...prev, [key]: !prev[key] }));

  const goToComment = (filePath: string) => {
    navigate(routeToHash({ name: "files", file: filePath, projectID: route.projectID }));
  };

  if (!summariesRailOpen) {
    return (
      <div className="flex h-full w-10 shrink-0 flex-col items-center border-l border-ink-700 bg-ink-950 py-2">
        <IconBtn
          label="Open summaries rail"
          onClick={() => setUi({ summariesRailOpen: true })}
        >
          <IconPanel size={15} />
        </IconBtn>
      </div>
    );
  }

  const tabBtn = (active: boolean) =>
    `flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md px-2 text-[13px] transition-colors ${
      active ? "bg-ink-600 text-txt-hi" : "text-txt-lo hover:text-txt-mid"
    }`;

  return (
    <aside className="flex h-full w-[340px] shrink-0 flex-col border-l border-ink-700 bg-[#0d0d0f]">
      <div className="flex items-center gap-2 px-2 pt-2">
        <div className="flex min-w-0 flex-1 rounded-lg border border-ink-600 p-0.5">
          <button
            type="button"
            role="tab"
            aria-selected={tab === "summaries"}
            className={tabBtn(tab === "summaries")}
            onClick={() => setTab("summaries")}
          >
            Summaries {entries.length}
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={tab === "comments"}
            className={tabBtn(tab === "comments")}
            onClick={() => setTab("comments")}
          >
            Comments {feedback.length}
          </button>
        </div>
        <IconBtn
          label="Collapse summaries rail"
          onClick={() => setUi({ summariesRailOpen: false })}
        >
          <IconPanel size={15} />
        </IconBtn>
      </div>

      {tab === "summaries" ? (
        <>
          <div className="flex items-center gap-1.5 px-3 pb-1 pt-2">
            <span
              className="flex items-center gap-1 font-mono text-2xs tabular-nums text-txt-faint"
              title={`${seenCount} of ${entries.length} summaries seen`}
            >
              <IconEye size={12} />
              {seenCount}/{entries.length}
            </span>
            <span className="ml-auto flex items-center gap-1">
              <IconBtn
                label="Reset seen progress"
                onClick={() =>
                  resetSeen(entries.map((e) => summaryKey(e.file.path, e.index)))
                }
              >
                <IconRefresh size={12} />
              </IconBtn>
              <IconBtn
                label="Collapse all summaries"
                onClick={() =>
                  setCollapsed(
                    Object.fromEntries(
                      entries.map((e) => [summaryKey(e.file.path, e.index), true]),
                    ),
                  )
                }
              >
                <IconChevronDown size={12} />
              </IconBtn>
            </span>
          </div>
          <div className="flex items-center gap-1.5 px-3 pb-2">
            <span className="text-2xs font-medium text-txt-lo">Complexity</span>
            {(
              [
                { key: "all", label: "All" },
                ...(counts.high ? [{ key: "high" as const, label: "High" }] : []),
                ...(counts.medium
                  ? [{ key: "medium" as const, label: "Medium" }]
                  : []),
                ...(counts.low ? [{ key: "low" as const, label: "Low" }] : []),
              ] as Array<{ key: SevFilter; label: string }>
            ).map((p) => (
              <button
                key={p.key}
                type="button"
                onClick={() => setFilter(p.key)}
                aria-pressed={filter === p.key}
                className={`rounded-md px-1.5 py-0.5 text-2xs transition-colors ${
                  filter === p.key
                    ? "bg-ink-600 text-txt-hi"
                    : "text-txt-lo hover:text-txt-mid"
                }`}
              >
                {p.label}
              </button>
            ))}
          </div>
          <div ref={listRef} className="relative min-h-0 flex-1 space-y-3 overflow-y-auto px-2 pb-4">
            {entries.length === 0 ? (
              <div className="px-1 py-8 text-center text-xs text-txt-faint">
                No summaries yet — they land with the describe pass.
              </div>
            ) : shown.length === 0 ? (
              <div className="px-1 py-8 text-center text-xs text-txt-faint">
                No {filter} summaries in this view.
              </div>
            ) : (
              groupByFile(shown).map((group) => (
                <section
                  key={group.file.path}
                  data-lr-summary-index={files.indexOf(group.file)}
                  className="space-y-1.5"
                >
                  <button
                    type="button"
                    onClick={() => scrollToCard(group.file)}
                    title={`Jump to ${group.file.path}`}
                    className={`block w-full truncate px-1 pt-1 text-left font-mono text-2xs transition-colors hover:text-txt-mid ${
                      activeIndex != null && group.file === files[activeIndex]
                        ? "text-txt-hi"
                        : "text-txt-lo"
                    }`}
                  >
                    {group.file.path}
                  </button>
                  {group.entries.map(({ summary, index }) => {
                    const key = summaryKey(group.file.path, index);
                    return (
                      <SummaryItem
                        key={key}
                        file={group.file}
                        sections={sectionsByFile.get(group.file.path) ?? []}
                        summary={summary}
                        index={index}
                        canComment={canComment}
                        collapsed={!!collapsed[key]}
                        onToggleCollapse={() => toggleCollapse(key)}
                      />
                    );
                  })}
                </section>
              ))
            )}
          </div>
        </>
      ) : (
        <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto px-2 pb-4 pt-2">
          <div className="flex items-center gap-1.5 px-1 text-2xs text-txt-faint">
            <span>
              {unresolved} unresolved · {feedback.length} total
            </span>
          </div>
          {feedback.length === 0 ? (
            <div className="px-1 py-8 text-center text-xs text-txt-faint">
              No comments yet — click a diff line to add one.
            </div>
          ) : (
            feedback.map((f) => (
              <div
                key={f.id}
                className="rounded-md border border-ink-700 bg-[#131316] px-2.5 py-2"
              >
                <button
                  type="button"
                  onClick={() => goToComment(f.filePath)}
                  title={`Open ${f.filePath} in the files view`}
                  className="block w-full truncate text-left font-mono text-2xs text-acc-blue hover:underline"
                >
                  {f.filePath} · L{f.startLine}
                  {f.endLine > f.startLine ? `–${f.endLine}` : ""}
                </button>
                <p className="mt-1 line-clamp-3 text-[13px] leading-relaxed text-txt-mid">
                  {f.body}
                </p>
                <div className="mt-1.5">
                  {f.resolved ? (
                    <Chip tone="green">Resolved ✓</Chip>
                  ) : (
                    <Chip tone="orange">Unresolved</Chip>
                  )}
                </div>
              </div>
            ))
          )}
        </div>
      )}
    </aside>
  );
}

function groupByFile(
  entries: RailEntry[],
): Array<{ file: LayerFile; entries: RailEntry[] }> {
  const groups = new Map<string, { file: LayerFile; entries: RailEntry[] }>();
  for (const e of entries) {
    let g = groups.get(e.file.path);
    if (!g) {
      g = { file: e.file, entries: [] };
      groups.set(e.file.path, g);
    }
    g.entries.push(e);
  }
  return [...groups.values()];
}
