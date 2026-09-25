import { Fragment, useCallback, useMemo, useRef, useState } from "react";
import type { ReactNode } from "react";
import type { DiffRow as DiffRowT, HunkSummary, Layer, LayerFile, ReviewFinding } from "../../types";
import { parseUnifiedDiff } from "../files/parseDiff";
import { toggleViewed, useUi } from "../../store";
import { useStack } from "../../lib/api";
import { useStackFile, useStackFiles } from "../../lib/layer-api";
import { FileHighlightProvider } from "../../lib/gpu-highlight";
import { addComment, closeComposer, openComposer, resolveComment, useReview } from "../../lib/feedback";
import { resetSeen, setSeen, summaryKey, useSeen } from "../../lib/seen";
import type { CommentDisplay } from "./DiffRow";
import {
  IconArrowUpRight,
  IconCheckCircle,
  IconChevronDown,
  IconComment,
  IconCopy,
  IconDiff,
  IconEye,
  IconEyeOff,
  IconFile,
  IconList,
  IconRefresh,
} from "../../ui/icons";
import { Chip, IconBtn, Kbd } from "../../ui/kit";
import { CommentBlock, DiffRow, FindingBlock, severityTone } from "./DiffRow";

// ---------- inline comment composer ----------

function CommentComposer({
  filePath,
  anchorLine,
  fileLevel,
}: {
  filePath: string;
  anchorLine: number;
  fileLevel: boolean;
}) {
  const [draft, setDraft] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const target = fileLevel ? `this file` : `line ${anchorLine}`;
  const save = async () => {
    if (!draft.trim() || saving) return;
    setSaving(true);
    setError(null);
    const ok = await addComment(draft);
    setSaving(false);
    if (!ok) setError("Save failed — is the letsreview server still running?");
  };
  return (
    <div className="mx-2 my-2 overflow-hidden rounded-lg border border-acc-blue/40 bg-[#141c26] shadow-pop">
      <div className="flex items-center gap-1.5 border-b border-acc-blue/20 px-3 py-2">
        <span className="flex h-4 w-4 items-center justify-center rounded-full bg-gradient-to-br from-blue-400 to-purple-500 text-[8px] font-bold text-[#0d1117]">
          Y
        </span>
        <span className="text-[11px] font-medium text-txt-hi">you</span>
        <span className="font-mono text-2xs text-txt-faint">
          {filePath} · {target}
        </span>
      </div>
      <textarea
        autoFocus
        value={draft}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={(e) => {
          if ((e.metaKey || e.ctrlKey) && e.key === "Enter") void save();
          if (e.key === "Escape") closeComposer();
        }}
        rows={3}
        placeholder={`What should change on ${target}?`}
        className="block w-full resize-y bg-transparent px-3 py-2 font-mono text-[13px] leading-relaxed text-txt-hi outline-none placeholder:text-txt-faint"
      />
      {error ? <div className="px-3 pb-1 text-2xs text-crit">{error}</div> : null}
      <div className="flex items-center gap-1.5 border-t border-acc-blue/20 px-3 py-2">
        <button
          type="button"
          onClick={() => void save()}
          disabled={!draft.trim() || saving}
          className="focus-ring h-7 rounded-md border border-acc-green/60 px-2.5 text-xs font-medium text-acc-green hover:bg-acc-green/10 disabled:pointer-events-none disabled:opacity-40"
        >
          {saving ? "Saving…" : "Save comment"}
        </button>
        <button
          type="button"
          onClick={closeComposer}
          className="focus-ring h-7 rounded-md border border-ink-500 px-2.5 text-xs text-txt-mid hover:bg-ink-700"
        >
          Cancel
        </button>
        <span className="ml-auto flex items-center gap-1 text-2xs text-txt-faint">
          <Kbd>⌘</Kbd>
          <Kbd>⏎</Kbd> save · <Kbd>esc</Kbd> cancel
        </span>
      </div>
      <div className="border-t border-acc-blue/10 bg-[#10161d] px-3 py-1 text-2xs text-txt-faint">
        Sent to the review agent when you submit the review
      </div>
    </div>
  );
}

// ---------- collapse bar between sections ----------

function CollapseBar({ count }: { count: number }) {
  return (
    <div className="flex h-8 items-center gap-2 border-y border-ink-700 bg-ink-850 px-3 text-xs text-txt-lo">
      <IconBtn label="Expand lines">
        <IconChevronDown size={12} />
      </IconBtn>
      <span>{count} unmodified lines</span>
    </div>
  );
}

// ---------- whitespace-only empty state ----------

function WhitespaceBody() {
  return (
    <div className="py-16 text-center">
      <IconFile size={32} className="mx-auto text-txt-faint" />
      <div className="mt-3 font-mono text-sm text-txt-hi">Whitespace changes only</div>
      <div className="mt-1 text-xs text-txt-lo">
        This file's only changes are whitespace, hidden by
        <br />
        your Hide whitespace setting.
      </div>
      <button
        type="button"
        className="mt-3 text-xs text-acc-orange underline underline-offset-2 hover:opacity-80"
      >
        Show whitespace
      </button>
    </div>
  );
}

// ---------- comment indexing ----------

function toDisplay(f: {
  id: string;
  filePath: string;
  startLine: number;
  endLine: number;
  body: string;
  resolved: boolean;
}): CommentDisplay {
  return {
    id: f.id,
    filePath: f.filePath,
    startLine: f.startLine,
    endLine: f.endLine,
    body: f.body,
    resolved: f.resolved,
  };
}

// ---------- hunk summaries (layering-pass digests) ----------

const HUNK_SEV_TONE: Record<string, "red" | "orange" | "neutral"> = {
  high: "red",
  medium: "orange",
  low: "neutral",
};

type SevFilter = "all" | "high" | "medium" | "low";

/** Scroll the diff to a line and flash the keyboard cursor on it. Shared
 * with the summaries rail, which lives outside the file cards. */
export function scrollToDiffLine(filePath: string, line: number) {
  const row = document.querySelector(
    `[data-kbd-file="${CSS.escape(filePath)}"][data-kbd-line="${line}"]`,
  );
  if (!(row instanceof HTMLElement)) return;
  row.scrollIntoView({ block: "center" });
  row.classList.add("kbd-cursor");
  window.setTimeout(() => row.classList.remove("kbd-cursor"), 1500);
}

/** First commentable range inside [start, end]: added lines win (new-file
 * numbers), else deleted lines (old-file numbers). Shared with the
 * summaries rail. */
export function commentTarget(
  sections: ReturnType<typeof parseUnifiedDiff>,
  start: number,
  end: number,
): { line: number; endLine: number; kind: "add" | "del" } | null {
  let addLo = 0;
  let addHi = 0;
  let delLo = 0;
  let delHi = 0;
  for (const sec of sections) {
    if (sec.type !== "rows") continue;
    for (const row of sec.rows) {
      if (row.type === "add" && row.newNo >= start && row.newNo <= end) {
        if (!addLo) addLo = row.newNo;
        addHi = row.newNo;
      } else if (row.type === "del" && row.oldNo >= start && row.oldNo <= end) {
        if (!delLo) delLo = row.oldNo;
        delHi = row.oldNo;
      }
    }
  }
  if (addLo) return { line: addLo, endLine: addHi, kind: "add" };
  if (delLo) return { line: delLo, endLine: delHi, kind: "del" };
  return null;
}

/** One digest card: range header, severity, seen toggle, go-to-line,
 * comment shortcut, collapsible body. Shared by the inline file-card list
 * and the summaries rail; seen state lives in the shared store so both
 * agree. Collapse state stays with the caller. */
export function SummaryItem({
  file,
  sections,
  summary,
  index,
  canComment,
  collapsed,
  onToggleCollapse,
}: {
  file: LayerFile;
  sections: ReturnType<typeof parseUnifiedDiff>;
  summary: HunkSummary;
  index: number;
  canComment: boolean;
  collapsed: boolean;
  onToggleCollapse: () => void;
}) {
  const seen = useSeen();
  const key = summaryKey(file.path, index);
  const isSeen = !!seen[key];
  const s = summary;
  const lines = s.end - s.start + 1;
  const target = commentTarget(sections, s.start, s.end);
  const commentHere = () => {
    if (target)
      openComposer(file.path, target.line, false, target.kind, target.endLine);
  };
  return (
    <div
      className={`mb-1.5 rounded-md border bg-[#131316] px-2.5 py-2 transition-colors ${
        isSeen ? "border-ink-700 opacity-70" : "border-ink-600"
      }`}
    >
      <div className="flex items-center gap-1.5">
        <button
          type="button"
          onClick={onToggleCollapse}
          aria-expanded={!collapsed}
          aria-label={collapsed ? "Expand summary" : "Collapse summary"}
          className="flex min-w-0 flex-1 items-center gap-1.5 text-left"
        >
          <IconChevronDown
            size={12}
            className={`shrink-0 text-txt-faint transition-transform ${collapsed ? "-rotate-90" : ""}`}
          />
          <span className="shrink-0 rounded bg-ink-700 px-1.5 py-px font-mono text-2xs font-normal tabular-nums text-txt-mid">
            {s.start === s.end ? `${s.start}` : `${s.start}–${s.end}`}
          </span>
          <span className="shrink-0 text-2xs text-txt-faint">
            {lines} {lines === 1 ? "line" : "lines"}
          </span>
          <Chip tone={HUNK_SEV_TONE[s.severity] ?? "neutral"}>
            {s.severity}
          </Chip>
        </button>
        <span className="ml-auto flex shrink-0 gap-0.5">
          <IconBtn
            label={isSeen ? "Mark as unseen" : "Mark as seen"}
            onClick={() => setSeen(key, !isSeen)}
          >
            {isSeen ? <IconEyeOff size={13} /> : <IconEye size={13} />}
          </IconBtn>
          <IconBtn
            label={`Go to line ${s.start}`}
            onClick={() => scrollToDiffLine(file.path, s.start)}
          >
            <IconArrowUpRight size={13} />
          </IconBtn>
          {canComment && target ? (
            <IconBtn label="Comment on this range" onClick={commentHere}>
              <IconComment size={13} />
            </IconBtn>
          ) : null}
        </span>
      </div>
      {collapsed ? null : (
        <div className="mt-1.5">
          <p className="text-[13px] leading-relaxed text-txt-mid">{s.text}</p>
          {canComment && target ? (
            <div className="mt-1.5 flex justify-end gap-1.5">
              <button
                type="button"
                onClick={commentHere}
                className="focus-ring flex h-7 items-center gap-1.5 rounded-md border border-ink-600 px-2 text-xs text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
              >
                <IconComment size={12} />
                Comment
              </button>
            </div>
          ) : null}
        </div>
      )}
    </div>
  );
}

function HunkSummaryList({
  file,
  sections,
  canComment,
}: {
  file: LayerFile;
  sections: ReturnType<typeof parseUnifiedDiff>;
  canComment: boolean;
}) {
  const [filter, setFilter] = useState<SevFilter>("all");
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const all = file.hunkSummaries ?? [];
  const seen = useSeen();
  const keyOf = (i: number) => summaryKey(file.path, i);
  const counts = useMemo(() => {
    const c: Record<string, number> = { high: 0, medium: 0, low: 0 };
    for (const s of all) c[s.severity] = (c[s.severity] ?? 0) + 1;
    return c;
  }, [all]);
  const seenCount = useMemo(
    () => all.filter((_, i) => seen[keyOf(i)]).length,
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [all, seen],
  );
  const shown =
    filter === "all"
      ? all.map((s, i) => ({ s, i }))
      : all
          .map((s, i) => ({ s, i }))
          .filter(({ s }) => s.severity === filter);
  const pills: Array<{ key: SevFilter; label: string }> = [
    { key: "all", label: `All ${all.length}` },
    ...(counts.high ? [{ key: "high" as const, label: `High ${counts.high}` }] : []),
    ...(counts.medium
      ? [{ key: "medium" as const, label: `Medium ${counts.medium}` }]
      : []),
    ...(counts.low ? [{ key: "low" as const, label: `Low ${counts.low}` }] : []),
  ];
  const toggleCollapse = (key: string) =>
    setCollapsed((prev) => ({ ...prev, [key]: !prev[key] }));
  const anyCollapsed = Object.values(collapsed).some(Boolean);
  const collapseAll = (value: boolean) =>
    setCollapsed(Object.fromEntries(all.map((_, i) => [keyOf(i), value])));
  return (
    <div className="border-b border-ink-700 bg-[#101014]">
      <div className="flex items-center gap-1.5 px-3 pb-1 pt-2">
        <span className="text-2xs font-semibold uppercase tracking-wide text-txt-faint">
          Summaries
        </span>
        {pills.map((p) => (
          <button
            key={p.key}
            type="button"
            onClick={() => setFilter(p.key)}
            aria-pressed={filter === p.key}
            className={`rounded-full border px-2 py-px text-2xs transition-colors ${
              filter === p.key
                ? "border-acc-blue/50 bg-acc-blue/10 text-txt-hi"
                : "border-ink-600 text-txt-lo hover:text-txt-mid"
            }`}
          >
            {p.label}
          </button>
        ))}
        <span
          className="ml-auto flex items-center gap-1.5 text-2xs text-txt-faint"
          title={`${seenCount} of ${all.length} summaries seen`}
        >
          <span className="font-mono tabular-nums">
            {seenCount}/{all.length}
          </span>
          <IconBtn
            label="Reset seen progress"
            onClick={() => resetSeen(all.map((_, i) => keyOf(i)))}
          >
            <IconRefresh size={12} />
          </IconBtn>
          <IconBtn
            label={anyCollapsed ? "Expand all" : "Collapse all"}
            onClick={() => collapseAll(!anyCollapsed)}
          >
            <IconChevronDown
              size={12}
              className={`transition-transform ${anyCollapsed ? "" : "rotate-180"}`}
            />
          </IconBtn>
        </span>
      </div>
      <div className="max-h-96 overflow-y-auto px-3 pb-2">
        {shown.map(({ s, i }) => {
          const key = keyOf(i);
          return (
            <SummaryItem
              key={key}
              file={file}
              sections={sections}
              summary={s}
              index={i}
              canComment={canComment}
              collapsed={!!collapsed[key]}
              onToggleCollapse={() => toggleCollapse(key)}
            />
          );
        })}
      </div>
    </div>
  );
}

// ---------- file card ----------

export function FileCard({ file, target }: { file: LayerFile; target: boolean }) {
  const [collapsed, setCollapsed] = useState(false);
  const [showSums, setShowSums] = useState(false);
  const viewed = useUi().viewedFiles[file.path] === true;
  const didScroll = useRef(false);
  const review = useReview();

  const canComment = review.status === "ready";
  const composer = review.composer;
  const composerHere = composer?.filePath === file.path;

  // Auto-scroll to the routed file card — inside a ref callback (no effects).
  const cardRef = useCallback(
    (el: HTMLDivElement | null) => {
      if (!el) {
        didScroll.current = false;
        return;
      }
      if (target && !didScroll.current) {
        didScroll.current = true;
        el.scrollIntoView({ block: "start" });
      }
    },
    [target],
  );

  // Feedback for this file, indexed by line. Line numbers follow the server's
  // convention: comments on added lines anchor to new numbers, deletions to
  // old numbers; startLine 0 means the whole file.
  const fileComments = useMemo(
    () => review.feedback.filter((f) => f.filePath === file.path).map(toDisplay),
    [review.feedback, file.path],
  );
  const byNew = useMemo(() => {
    const map = new Map<number, CommentDisplay[]>();
    for (const c of fileComments) {
      if (c.startLine === 0) continue;
      for (let line = c.startLine; line <= Math.max(c.startLine, c.endLine); line++) {
        map.set(line, [...(map.get(line) ?? []), c]);
      }
    }
    return map;
  }, [fileComments]);

  const onCommentLine = (row: DiffRowT) => {
    if (!canComment) return;
    if (row.type === "add") openComposer(file.path, row.newNo, false, "add");
    if (row.type === "del") openComposer(file.path, row.oldNo, false, "del");
  };

  const resolve = (id: string) => void resolveComment(id);

  // Pipeline findings for this file, anchored at their reported line. They
  // render inline under the diff line, mirroring reviewer comments.
  const stackEntry = useStack();
  const fileFindings = useMemo(
    () =>
      stackEntry.status === "ready"
        ? stackEntry.stack.findings.filter((f) => f.file === file.path)
        : [],
    [stackEntry, file.path],
  );
  const findingsByLine = useMemo(() => {
    const map = new Map<number, ReviewFinding[]>();
    for (const f of fileFindings) {
      if (!f.line) continue; // line 0 → file-level finding
      map.set(f.line, [...(map.get(f.line) ?? []), f]);
    }
    return map;
  }, [fileFindings]);

  // Line numbers presentable under a rendered row. Findings whose line is
  // context, collapsed, or truncated render once at the top of the card.
  // The files-overview payload strips per-file diffs (payload size). The
  // files view bulk-loads every diff in one request; a card that still
  // arrives without one falls back to its single-file endpoint. Layer pages
  // already carry diffs and trigger no fetch at all.
  const needDiff = !file.diff && !file.whitespaceOnly;
  const bulk = useStackFiles(needDiff);
  // While the bulk load is in flight, hold the single-file fallback: files
  // must never be fetched one by one. Once it lands the parent list carries
  // the diffs; a card still empty then (or a bulk error) falls back to its
  // single-file endpoint.
  const fileEntry = useStackFile(needDiff && bulk.status !== "loading" ? file.path : undefined);
  const renderFile =
    needDiff && fileEntry.status === "ready" ? { ...file, diff: fileEntry.file.diff } : file;
  const sections = useMemo(() => parseUnifiedDiff(renderFile.diff), [renderFile.diff]);
  const claimable = useMemo(() => {
    const set = new Set<number>();
    for (const sec of sections) {
      if (sec.type !== "rows") continue;
      for (const row of sec.rows) {
        if (row.type === "add") set.add(row.newNo);
        else if (row.type === "del") set.add(row.oldNo);
      }
    }
    return set;
  }, [sections]);
  const unanchoredFindings = useMemo(
    () => fileFindings.filter((f) => f.line === 0 || !claimable.has(f.line)),
    [fileFindings, claimable],
  );

  // Line comments anchor to new-file line numbers when possible (the server's
  // line convention); deleted lines only claim a number when no added line
  // shares it, so one number never paints two panes.
  const addNewNos = useMemo(() => {
    const set = new Set<number>();
    for (const sec of sections) {
      if (sec.type !== "rows") continue;
      for (const row of sec.rows) {
        if (row.type === "add") set.add(row.newNo);
      }
    }
    return set;
  }, [sections]);

  const renderRow = (row: DiffRowT, key: number): ReactNode => {
    // All comments anchored to this line render, stacked (never dropped).
    const lineComments =
      row.type === "add"
        ? byNew.get(row.newNo)
        : row.type === "del" && !addNewNos.has(row.oldNo)
          ? byNew.get(row.oldNo)
          : undefined;
    // Findings anchor like comments: added lines claim new numbers first.
    const lineFindings =
      row.type === "add"
        ? findingsByLine.get(row.newNo)
        : row.type === "del" && !addNewNos.has(row.oldNo)
          ? findingsByLine.get(row.oldNo)
          : undefined;
    const composerNode =
      composerHere && !composer?.fileLevel && composer.line !== 0 && composer.kind === row.type &&
      ((row.type === "add" && row.newNo === composer.line) ||
        (row.type === "del" && row.oldNo === composer.line)) ? (
        <CommentComposer filePath={file.path} anchorLine={composer.line} fileLevel={false} />
      ) : null;
    return (
      <Fragment key={key}>
        {/* data-kbd-* drives the vim-style cursor/selection in the files view */}
        <div
          className="contents"
          data-kbd-file={file.path}
          data-kbd-kind={row.type}
          data-kbd-line={row.type === "del" ? row.oldNo : row.newNo}
        >
          <DiffRow
            row={row}
            lang={file.lang}
            comments={lineComments}
            onResolve={resolve}
            onComment={canComment ? onCommentLine : undefined}
          />
        </div>
        {lineFindings?.map((f) => <FindingBlock key={f.id} finding={f} />)}
        {composerNode}
      </Fragment>
    );
  };

  const slash = file.path.lastIndexOf("/");
  const dir = slash === -1 ? "" : file.path.slice(0, slash + 1);
  const base = slash === -1 ? file.path : file.path.slice(slash + 1);

  const RANK: Record<string, number> = { critical: 0, major: 1, minor: 2, trivial: 3 };
  const maxSeverity = fileFindings.reduce(
    (acc, f) => ((RANK[f.severity] ?? 9) < (RANK[acc] ?? 9) ? f.severity : acc),
    "trivial",
  );

  return (
    <div
      ref={cardRef}
      className="scroll-mt-[52px] overflow-visible rounded-lg border border-ink-700 bg-[#131316]"
    >
      {/* header */}
      <div className="flex h-10 items-center gap-2 border-b border-ink-700 bg-[#17171a] px-3">
        <button
          type="button"
          aria-label="Toggle file"
          className="flex h-6 w-6 shrink-0 items-center justify-center rounded text-txt-lo hover:bg-ink-700 hover:text-txt-hi"
          onClick={() => setCollapsed((c) => !c)}
        >
          <IconChevronDown
            size={14}
            className={`transition-transform ${collapsed ? "-rotate-90" : ""}`}
          />
        </button>
        <span className="shrink-0 rounded border border-ink-600 px-1 font-mono text-[9px] uppercase text-txt-faint">
          {file.lang}
        </span>
        <span
          className="min-w-0 truncate font-mono text-[13px]"
          title={file.summary ? `${file.path} — ${file.summary}` : file.path}
        >
          {dir && <span className="text-txt-faint">{dir}</span>}
          <span className="text-txt-hi">{base}</span>
        </span>
        <IconBtn
          label="Copy path"
          onClick={() => {
            void navigator.clipboard?.writeText(file.path);
          }}
        >
          <IconCopy size={13} />
        </IconBtn>

        <div className="ml-auto flex shrink-0 items-center gap-1.5">
          {fileFindings.length > 0 ? (
            <Chip tone={severityTone(maxSeverity).chip}>
              {fileFindings.length} {fileFindings.length === 1 ? "finding" : "findings"}
            </Chip>
          ) : null}
          {(renderFile.hunkSummaries?.length ?? 0) > 0 ? (
            <button
              type="button"
              onClick={() => setShowSums((v) => !v)}
              title="Per-hunk change summaries from the layering pass"
              className={`flex h-7 items-center gap-1.5 rounded-md border px-2 text-xs transition-colors ${
                showSums
                  ? "border-acc-blue/40 bg-acc-blue/10 text-txt-hi"
                  : "border-ink-600 text-txt-mid hover:bg-ink-700"
              }`}
            >
              Summaries {renderFile.hunkSummaries!.length}
            </button>
          ) : null}
          {file.added > 0 && <Chip tone="green">+{file.added}</Chip>}
          {file.deleted > 0 && <Chip tone="red">−{file.deleted}</Chip>}
          <IconBtn
            label="Add file comment"
            onClick={() => {
              if (canComment) openComposer(file.path, 0, true, "file");
            }}
          >
            <IconComment size={14} />
          </IconBtn>
          <IconBtn label="Outline">
            <IconList size={14} />
          </IconBtn>
          <IconBtn label="Diff settings">
            <IconDiff size={14} />
          </IconBtn>
          <button
            type="button"
            onClick={() => toggleViewed(file.path)}
            className={`flex h-7 items-center gap-1.5 rounded-md border px-2 text-xs transition-colors ${
              viewed
                ? "border-acc-green/40 bg-acc-greenDim text-acc-green"
                : "border-ink-600 text-txt-mid hover:bg-ink-700"
            }`}
          >
            <IconCheckCircle size={13} />
            {viewed ? "Viewed" : "Mark viewed"}
          </button>
        </div>
      </div>

      {/* body */}
      {!collapsed &&
        (file.whitespaceOnly ? (
          <WhitespaceBody />
        ) : needDiff && (fileEntry.status === "loading" || bulk.status === "loading") ? (
          <div className="flex items-center gap-2 rounded-b-lg border border-t-0 border-ink-700 px-3 py-8 text-xs text-txt-faint">
            <IconDiff size={14} className="animate-pulse" />
            Loading full diff…
          </div>
        ) : needDiff && fileEntry.status === "error" && bulk.status === "error" ? (
          <div className="rounded-b-lg border border-t-0 border-ink-700 px-3 py-8 text-center text-xs text-crit">
            Couldn't load this file's diff — is the letsreview server still running?
          </div>
        ) : (
          <FileHighlightProvider path={file.path} sections={sections}>
            <div>
              {/* per-hunk change summaries from the layering pass */}
              {showSums && (renderFile.hunkSummaries?.length ?? 0) > 0 ? (
                <HunkSummaryList
                  file={renderFile}
                  sections={sections}
                  canComment={canComment}
                />
              ) : null}
              {/* file-level comments and the file-level composer */}
              {composerHere && composer?.fileLevel ? (
                <CommentComposer filePath={file.path} anchorLine={0} fileLevel />
              ) : null}
              {fileComments
                .filter((c) => c.startLine === 0)
                .map((c) => (
                  <CommentBlock key={c.id} comment={c} onResolve={resolve} />
                ))}
              {/* findings whose line is not a rendered change (context,
                  collapsed, or truncated) render once at the top */}
              {unanchoredFindings.map((f) => (
                <FindingBlock key={f.id} finding={f} showLine={f.line !== 0} />
              ))}
              {sections.map((sec, s) =>
                sec.type === "collapsed" ? (
                  <CollapseBar key={s} count={sec.count} />
                ) : (
                  <Fragment key={s}>
                    {sec.rows.map((row, r) => renderRow(row, r))}
                  </Fragment>
                ),
              )}
            </div>
          </FileHighlightProvider>
        ))}
    </div>
  );
}

// ---------- files view ----------

export function FilesView({ layer, fileIndex }: { layer: Layer; fileIndex?: number }) {
  return (
    <div className="flex flex-col gap-3 px-6 pb-16">
      {layer.files.map((f, i) => (
        <FileCard key={`${f.path}-${i}`} file={f} target={fileIndex === i} />
      ))}
    </div>
  );
}
