import { memo, useMemo, type ReactNode } from "react";
import type { CommitChip, DiffRow as DiffRowT, GutterChip, ReviewFinding } from "../../types";
import { Chip } from "../../ui/kit";
import { highlight } from "./Syntax";

// ---------- shared class fragments ----------
const NUM_CLS =
  "flex w-12 shrink-0 select-none items-start justify-end border-r border-ink-700 pr-2 pt-px font-mono text-xs leading-[22px] text-[#6e7681]";
const CODE_CLS =
  "min-w-0 flex-1 whitespace-pre-wrap [overflow-wrap:break-word] pl-3 font-mono text-[13px] leading-[22px] text-[#c9d1d9]";

function NumCell({ n }: { n?: number }) {
  return <span className={NUM_CLS}>{n ?? ""}</span>;
}

function CodeCell({ code, lang }: { code: string; lang: string }) {
  const spans = useMemo(() => highlight(code, lang), [code, lang]);
  return <span className={CODE_CLS}>{spans}</span>;
}

/** Plain pane for context rows. */
function CtxPane({ no, code, lang }: { no: number; code: string; lang: string }) {
  return (
    <div className="flex">
      <NumCell n={no} />
      <CodeCell code={code} lang={lang} />
    </div>
  );
}

/** Inline reviewer comments rendered under the anchored diff line. */
export function CommentBlock({
  comment,
  onResolve,
}: {
  comment: CommentDisplay;
  onResolve?: (id: string) => void;
}) {
  return (
    <div
      className={`border-y px-3 py-2 ${
        comment.resolved ? "border-acc-green/20 bg-[#101c14]" : "border-ink-600 bg-[#191922]"
      }`}
    >
      <div className="flex items-center gap-1.5">
        <span className="flex h-4 w-4 items-center justify-center rounded-full bg-gradient-to-br from-blue-400 to-purple-500 text-[8px] font-bold text-[#0d1117]">
          Y
        </span>
        <b className="text-[11px] font-medium text-txt-hi">you</b>
        <span className="text-[10px] text-txt-faint">
          lines {comment.startLine === 0 ? "file" : comment.startLine}
          {comment.endLine > comment.startLine ? `–${comment.endLine}` : ""}
        </span>
        {comment.resolved ? (
          <span className="ml-auto rounded border border-acc-green/40 px-1.5 text-[10px] font-medium text-acc-green">
            Resolved ✓
          </span>
        ) : onResolve ? (
          <button
            type="button"
            onClick={() => onResolve(comment.id)}
            className="ml-auto rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
          >
            Resolve
          </button>
        ) : null}
      </div>
      <p className="mt-1 whitespace-pre-wrap text-[13px] leading-relaxed text-txt-mid">
        {comment.body}
      </p>
    </div>
  );
}

export interface CommentDisplay {
  id: string;
  startLine: number;
  endLine: number;
  body: string;
  resolved: boolean;
}

// ---------- review findings (pipeline bot comments) ----------

const SEVERITY_TONE: Record<string, { text: string; border: string; bg: string; chip: "red" | "orange" | "yellow" | "neutral" }> = {
  critical: { text: "text-crit", border: "border-l-crit", bg: "bg-[#2b1618]", chip: "red" },
  major: { text: "text-major", border: "border-l-major", bg: "bg-[#2b1f14]", chip: "orange" },
  minor: { text: "text-minor", border: "border-l-minor", bg: "bg-[#282414]", chip: "yellow" },
  trivial: { text: "text-txt-faint", border: "border-l-ink-500", bg: "bg-[#191922]", chip: "neutral" },
};

const FINDING_LABEL_TONE: Record<string, "red" | "orange" | "blue" | "green" | "neutral"> = {
  Critical: "red",
  "Needs author action": "orange",
  Correctness: "blue",
  "Quick win": "green",
};

export function severityTone(severity: string) {
  return SEVERITY_TONE[severity] ?? SEVERITY_TONE.trivial;
}

/** Pipeline finding rendered inline under the diff line it reports. */
export function FindingBlock({
  finding,
  showLine,
}: {
  finding: ReviewFinding;
  showLine?: boolean;
}) {
  const tone = severityTone(finding.severity);
  return (
    <div className={`border-y border-l-[3px] border-ink-700 ${tone.border} ${tone.bg} px-3 py-2`}>
      <div className="flex items-center gap-1.5">
        <span className="flex h-4 w-4 items-center justify-center rounded-full bg-gradient-to-br from-orange-400 to-pink-500 text-[8px] font-bold text-[#0d1117]">
          R
        </span>
        <b className="text-[11px] font-medium text-txt-hi">reviewer bot</b>
        <span className={`text-2xs font-semibold uppercase ${tone.text}`}>{finding.severity}</span>
        <span className="font-mono text-[10px] text-txt-faint">{finding.id}</span>
        {showLine ? (
          <span className="text-[10px] text-txt-faint">line {finding.line}</span>
        ) : null}
        <span className="ml-auto text-[10px] text-txt-faint">{finding.status}</span>
      </div>
      <p className="mt-1 text-[13px] font-medium leading-relaxed text-txt-hi">{finding.title}</p>
      {finding.detail ? (
        <p className="mt-0.5 whitespace-pre-wrap text-[13px] leading-relaxed text-txt-mid">
          {finding.detail}
        </p>
      ) : null}
      {finding.labels.length > 0 ? (
        <div className="mt-1.5 flex flex-wrap gap-1.5">
          {finding.labels.map((l) => (
            <Chip key={l} tone={FINDING_LABEL_TONE[l] ?? "neutral"}>
              {l}
            </Chip>
          ))}
        </div>
      ) : null}
    </div>
  );
}

/** Gutter chip attached under a changed row inside its pane. */
export function GutterChipBlock({ chip }: { chip: GutterChip }) {
  const add = chip.kind === "add";
  return (
    <div
      className={`flex items-center gap-1 border-y px-2 py-0.5 ${
        add ? "border-acc-green/20 bg-[#1a2b1f]" : "border-crit/20 bg-[#2b1618]"
      }`}
    >
      <span className={`font-mono text-[11px] ${add ? "text-acc-green" : "text-crit"}`}>
        {add ? "+" : "−"} {chip.text}
      </span>
      <span className="text-[10px] text-txt-faint">
        {add ? "added" : "deleted"} · {chip.range}
      </span>
    </div>
  );
}

/** Floating commit attribution pill, rendered above the first changed row. */
export function CommitChipRow({ commit }: { commit: CommitChip }) {
  return (
    <div className="flex justify-end py-1 pr-3">
      <div className="flex items-center gap-1.5 rounded-md border border-ink-600 bg-ink-800 px-2 py-0.5 text-xs text-txt-mid shadow-pop">
        <span className="h-4 w-4 rounded-full bg-gradient-to-br from-orange-400 to-pink-500" />
        <b className="font-medium text-txt-hi">{commit.author}</b>
        <span className="text-txt-faint">{commit.date}</span>
      </div>
    </div>
  );
}

// ---------- one logical diff line: [1fr_6px_1fr] grid ----------

export const DiffRow = memo(function DiffRow({
  row,
  lang,
  showCommit = false,
  commit,
  comments,
  onResolve,
  onComment,
}: {
  row: DiffRowT;
  lang: string;
  showCommit?: boolean;
  commit?: CommitChip;
  comments?: CommentDisplay[];
  onResolve?: (id: string) => void;
  onComment?: (row: DiffRowT) => void;
}) {
  const commitNode: ReactNode = showCommit && commit ? <CommitChipRow commit={commit} /> : null;
  const commentNode: ReactNode = comments?.length ? (
    <>
      {comments.map((c) => (
        <CommentBlock key={c.id} comment={c} onResolve={onResolve} />
      ))}
    </>
  ) : null;

  if (row.type === "ctx") {
    return (
      <>
        {commitNode}
        <div className="grid grid-cols-[1fr_6px_1fr]">
          <CtxPane no={row.oldNo} code={row.oldCode} lang={lang} />
          <div />
          <CtxPane no={row.newNo} code={row.newCode} lang={lang} />
        </div>
      </>
    );
  }

  const clickable = onComment ? { onClick: () => onComment(row) } : {};
  const cursor = onComment ? "cursor-pointer" : "";

  if (row.type === "add") {
    const chipNode: ReactNode = row.chips?.length ? (
      <>
        {row.chips.map((c, i) => (
          <GutterChipBlock key={i} chip={c} />
        ))}
      </>
    ) : null;
    return (
      <>
        {commitNode}
        <div className="grid grid-cols-[1fr_6px_1fr]">
          <div className="hatch" />
          <div />
          <div className="min-w-0">
            <div
              {...clickable}
              title={onComment ? "Click to comment on this line" : undefined}
              className={`group flex border-l-2 border-diff-addBar bg-diff-addBg ${cursor}`}
            >
              <NumCell n={row.newNo} />
              <CodeCell code={row.newCode} lang={lang} />
              <span className="mr-2 hidden shrink-0 self-center text-xs text-txt-lo group-hover:inline">
                ＋
              </span>
            </div>
            {commentNode}
            {chipNode}
          </div>
        </div>
      </>
    );
  }

  // del
  const chipNode: ReactNode = row.chips?.length ? (
    <>
      {row.chips.map((c, i) => (
        <GutterChipBlock key={i} chip={c} />
      ))}
    </>
  ) : null;
  return (
    <>
      {commitNode}
      <div className="grid grid-cols-[1fr_6px_1fr]">
        <div className="min-w-0">
          <div
            {...clickable}
            title={onComment ? "Click to comment on this line" : undefined}
            className={`group flex border-l-2 border-diff-delBar bg-diff-delBg ${cursor}`}
          >
            <NumCell n={row.oldNo} />
            <CodeCell code={row.oldCode} lang={lang} />
            <span className="mr-2 hidden shrink-0 self-center text-xs text-txt-lo group-hover:inline">
              ＋
            </span>
          </div>
          {commentNode}
          {chipNode}
        </div>
        <div />
        <div className="hatch" />
      </div>
    </>
  );
});
