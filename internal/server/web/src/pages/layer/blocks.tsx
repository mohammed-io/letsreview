import { useState, type ReactNode } from "react";
import type { ReviewFinding } from "../../types";
import { projectIDFromHash } from "../../lib/api";
import { keys, queryClient } from "../../lib/query";
import { Chip } from "../../ui/kit";
import { highlight } from "./Syntax";

// ---------- comment / finding panels ----------
//
// DOM blocks anchored under their diff rows by the canvas renderer (and by
// the comments/history pages for full-comment bodies). Row painting itself
// lives in components/canvas — nothing here renders diff rows.

/** Inline reviewer comments rendered under the anchored diff line. */
export interface CommentDisplay {
  id: string;
  filePath: string;
  startLine: number;
  endLine: number;
  body: string;
  resolved: boolean;
  /** Set once the comment was sent to the review agent. */
  sentAt?: string;
}

export function CommentBlock({
  comment,
  onResolve,
  onSend,
}: {
  comment: CommentDisplay;
  onResolve?: (id: string) => void;
  onSend?: (id: string) => void;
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
        ) : (
          <span className="ml-auto flex items-center gap-1.5">
            {onSend ? (
              comment.sentAt ? (
                <span className="rounded border border-acc-blue/40 px-1.5 py-px text-[10px] font-medium text-acc-blue">
                  Sent to agent ✓
                </span>
              ) : (
                <button
                  type="button"
                  onClick={() => onSend(comment.id)}
                  className="rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
                >
                  Send to agent
                </button>
              )
            ) : null}
            {onResolve ? (
              <button
                type="button"
                onClick={() => onResolve(comment.id)}
                className="rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
              >
                Resolve
              </button>
            ) : null}
          </span>
        )}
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
      {state === "error" ? <div className="bg-[#12261a] px-3 py-1 text-2xs text-crit">{err}</div> : null}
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
