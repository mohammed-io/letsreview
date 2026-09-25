import { memo, useState, type ReactNode } from "react";
import type { CommitChip, DiffRow as DiffRowT, GutterChip, ReviewFinding } from "../../types";
import { projectIDFromHash } from "../../lib/api";
import { keys, queryClient } from "../../lib/query";
import { useGpuLine, type SideName } from "../../lib/gpu-highlight";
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

/** Code cell: gpu-lexer spans when ready, regex fallback otherwise. */
function CodeCell({ code, lang, side, no }: { code: string; lang: string; side: SideName; no?: number }) {
  const gpu = useGpuLine(side, no, code);
  return <span className={CODE_CLS}>{gpu ?? highlight(code, lang)}</span>;
}

/** Plain pane for context rows. */
function CtxPane({ no, code, lang, side }: { no: number; code: string; lang: string; side: SideName }) {
  return (
    <div className="flex min-w-0">
      <NumCell n={no} />
      <CodeCell code={code} lang={lang} side={side} no={no} />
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
      <RichText
        text={comment.body}
        ctx={{
          filePath: comment.filePath,
          startLine: comment.startLine,
          endLine: comment.endLine > comment.startLine ? comment.endLine : comment.startLine,
        }}
      />
    </div>
  );
}

export interface CommentDisplay {
  id: string;
  filePath: string;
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

// ---------- rich bodies: prose + suggested-change code blocks ----------

/** Guess a highlight language from the file path (for unlabeled fences). */
function langFromPath(path: string): string {
  const ext = path.slice(path.lastIndexOf(".") + 1).toLowerCase();
  const map: Record<string, string> = {
    ts: "typescript", tsx: "typescript", js: "javascript", jsx: "javascript",
    rb: "ruby", go: "go", py: "python", rs: "rust", sql: "sql", sh: "bash",
    yml: "yaml", yaml: "yaml", json: "json", css: "css", erb: "ruby",
  };
  return map[ext] ?? "";
}

/**
 * "Apply changes" for a suggested-change code block: replaces the anchored
 * line range in the working tree via the server, then the stack refreshes
 * with the applied edit on the next poll.
 */
export function SuggestionBlock({
  code,
  lang,
  filePath,
  startLine,
  endLine,
}: {
  code: string;
  lang: string;
  filePath?: string;
  startLine: number;
  endLine: number;
}) {
  const [state, setState] = useState<"idle" | "saving" | "applied" | "error">("idle");
  const [err, setErr] = useState<string | null>(null);
  const canApply = !!filePath && startLine >= 1 && endLine >= startLine;
  const apply = async () => {
    if (!canApply || state === "saving") return;
    setState("saving");
    setErr(null);
    try {
      const projectID = projectIDFromHash();
      const res = await fetch(`/api/projects/${projectID}/apply-suggestion`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ filePath, startLine, endLine, code }),
      });
      if (!res.ok) throw new Error(String(res.status));
      setState("applied");
      // The working tree changed under us — reload the stack now instead
      // of waiting for the revision poll; it re-records the baseline.
      if (projectID) {
        void queryClient.invalidateQueries({
          queryKey: keys.stack(projectID),
        });
      }
    } catch {
      setState("error");
      setErr("Apply failed — check the server log");
    }
  };
  return (
    <div className="mt-1.5 overflow-hidden rounded-md border border-acc-green/30">
      <div className="flex items-center gap-1.5 bg-[#12261a] px-2 py-1 text-2xs font-medium text-acc-green">
        <span>Suggested change</span>
        <button
          type="button"
          onClick={() => void apply()}
          disabled={!canApply || state === "saving" || state === "applied"}
          title={canApply ? "Write this suggestion into the file" : "No file/line to anchor this suggestion to"}
          className={`ml-auto rounded border px-2 py-px font-medium transition-colors ${
            state === "applied"
              ? "border-acc-green/40 text-acc-green/70"
              : "border-acc-green/60 text-acc-green hover:bg-acc-green/10 disabled:pointer-events-none disabled:opacity-40"
          }`}
        >
          {state === "applied" ? "Applied ✓" : state === "saving" ? "Applying…" : "Apply changes"}
        </button>
      </div>
      <pre className="overflow-x-auto bg-[#0f1512] px-2 py-1.5 font-mono text-[12px] leading-[20px] text-[#c9d1d9]">
        {highlight(code, lang || (filePath ? langFromPath(filePath) : ""))}
      </pre>
      {state === "error" ? <div className="bg-[#12261a] px-2 py-1 text-2xs text-crit">{err}</div> : null}
    </div>
  );
}

/** Finding/comment body: prose paragraphs with fenced code as suggestions. */
export function RichText({
  text,
  ctx,
}: {
  text: string;
  ctx?: { filePath?: string; startLine?: number; endLine?: number };
}) {
  const parts: ReactNode[] = [];
  const re = /```(\w*)\n([\s\S]*?)```/g;
  let last = 0;
  let m: RegExpExecArray | null;
  let key = 0;
  while ((m = re.exec(text)) !== null) {
    if (m.index > last) {
      parts.push(
        <p key={key++} className="whitespace-pre-wrap text-[13px] leading-relaxed text-txt-mid">
          {text.slice(last, m.index)}
        </p>,
      );
    }
    parts.push(
      <SuggestionBlock
        key={key++}
        code={m[2].replace(/\n$/, "")}
        lang={m[1] ?? ""}
        filePath={ctx?.filePath}
        startLine={ctx?.startLine ?? 0}
        endLine={ctx?.endLine ?? 0}
      />,
    );
    last = m.index + m[0].length;
  }
  if (last < text.length) {
    parts.push(
      <p key={key++} className="whitespace-pre-wrap text-[13px] leading-relaxed text-txt-mid">
        {text.slice(last)}
      </p>,
    );
  }
  return <div className="mt-0.5">{parts}</div>;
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
        <RichText
          text={finding.detail}
          ctx={{ filePath: finding.file, startLine: finding.line, endLine: finding.line }}
        />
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
        <div className="grid grid-cols-[minmax(0,1fr)_6px_minmax(0,1fr)]">
          <CtxPane no={row.oldNo} code={row.oldCode} lang={lang} side="old" />
          <div />
          <CtxPane no={row.newNo} code={row.newCode} lang={lang} side="new" />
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
        <div className="grid grid-cols-[minmax(0,1fr)_6px_minmax(0,1fr)]">
          <div className="hatch" />
          <div />
          <div className="min-w-0">
            <div
              {...clickable}
              title={onComment ? "Click to comment on this line" : undefined}
              className={`group flex border-l-2 border-diff-addBar bg-diff-addBg ${cursor}`}
            >
              <NumCell n={row.newNo} />
              <CodeCell code={row.newCode} lang={lang} side="new" no={row.newNo} />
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
      <div className="grid grid-cols-[minmax(0,1fr)_6px_minmax(0,1fr)]">
        <div className="min-w-0">
          <div
            {...clickable}
            title={onComment ? "Click to comment on this line" : undefined}
            className={`group flex border-l-2 border-diff-delBar bg-diff-delBg ${cursor}`}
          >
            <NumCell n={row.oldNo} />
            <CodeCell code={row.oldCode} lang={lang} side="old" no={row.oldNo} />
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
