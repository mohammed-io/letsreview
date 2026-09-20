import { Fragment, useCallback, useMemo, useRef, useState } from "react";
import type { ReactNode } from "react";
import type { DiffRow as DiffRowT, Layer, LayerFile, ReviewFinding } from "../../types";
import { toggleViewed, useUi } from "../../store";
import { useStack } from "../../lib/api";
import { addComment, closeComposer, openComposer, resolveComment, useReview } from "../../lib/feedback";
import type { CommentDisplay } from "./DiffRow";
import {
  IconCheckCircle,
  IconChevronDown,
  IconComment,
  IconCopy,
  IconDiff,
  IconFile,
  IconList,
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
  startLine: number;
  endLine: number;
  body: string;
  resolved: boolean;
}): CommentDisplay {
  return { id: f.id, startLine: f.startLine, endLine: f.endLine, body: f.body, resolved: f.resolved };
}

// ---------- file card ----------

function FileCard({ file, target }: { file: LayerFile; target: boolean }) {
  const [collapsed, setCollapsed] = useState(false);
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
  const claimable = useMemo(() => {
    const set = new Set<number>();
    for (const sec of file.sections) {
      if (sec.type !== "rows") continue;
      for (const row of sec.rows) {
        if (row.type === "add") set.add(row.newNo);
        else if (row.type === "del") set.add(row.oldNo);
      }
    }
    return set;
  }, [file]);
  const unanchoredFindings = useMemo(
    () => fileFindings.filter((f) => f.line === 0 || !claimable.has(f.line)),
    [fileFindings, claimable],
  );

  // Line comments anchor to new-file line numbers when possible (the server's
  // line convention); deleted lines only claim a number when no added line
  // shares it, so one number never paints two panes.
  const addNewNos = useMemo(() => {
    const set = new Set<number>();
    for (const sec of file.sections) {
      if (sec.type !== "rows") continue;
      for (const row of sec.rows) {
        if (row.type === "add") set.add(row.newNo);
      }
    }
    return set;
  }, [file]);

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
        <DiffRow
          row={row}
          lang={file.lang}
          comments={lineComments}
          onResolve={resolve}
          onComment={canComment ? onCommentLine : undefined}
        />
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
        ) : (
          <div>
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
            {file.sections.map((sec, s) =>
              sec.type === "collapsed" ? (
                <CollapseBar key={s} count={sec.count} />
              ) : (
                <Fragment key={s}>
                  {sec.rows.map((row, r) => renderRow(row, r))}
                </Fragment>
              ),
            )}
          </div>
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
