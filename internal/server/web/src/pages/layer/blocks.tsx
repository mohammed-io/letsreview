import { useId, useState, type ReactNode } from "react";
import type { ReviewFinding } from "../../types";
import { projectIDFromHash } from "../../lib/api";
import { keys, queryClient } from "../../lib/query";
import { Chip } from "../../ui/kit";
import { IconChevronDown } from "../../ui/icons";
import { highlight } from "./Syntax";
import { findingKind, isSimplification, type FindingContext } from "./finding-context";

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

/** Tone for optional-advice findings: advice, not a defect report. */
const SIMPL_TONE = {
  text: "text-acc-blue",
  border: "border-l-acc-blue",
  bg: "bg-[#121a26]",
  chip: "blue" as const,
};

function statusTone(status: string): string {
  return status === "Needs author action" ? "text-major" : "text-txt-faint";
}

/** Pipeline finding rendered inline under the diff line it reports (and in
 * the overview's grouped list, where it also shows a code-context preview).
 *
 * Hierarchy, top to bottom: severity + kind + location first, title, a
 * concise lead from the detail, then progressive disclosure — supporting
 * labels and the full detail (evidence, remediation, suggested changes)
 * behind a toggle. Simplifications render as advice, visually separate from
 * defects. */
export function FindingBlock({
  finding,
  showLine,
  showFile,
  context,
  onOpen,
}: {
  finding: ReviewFinding;
  /** Show the reported line (off when the block sits under that line). */
  showLine?: boolean;
  /** Show the file path (off when the block sits inside that file's card). */
  showFile?: boolean;
  /** Code-context rows from the parsed diff, when the line is rendered. */
  context?: FindingContext | null;
  /** When set, the location becomes a keyboard-reachable jump control. */
  onOpen?: () => void;
}) {
  const [open, setOpen] = useState(false);
  const detailId = useId();
  const simpl = isSimplification(finding);
  const kind = findingKind(finding);
  const tone = simpl ? SIMPL_TONE : severityTone(finding.severity);

  // Concise default explanation: the detail's first paragraph (or the prose
  // before its first code fence). Everything past it — and any lead long
  // enough to stop scanning — waits behind Details.
  const detail = finding.detail.trim();
  const fenceAt = detail.indexOf("```");
  const paraAt = detail.indexOf("\n\n");
  const leadAt =
    fenceAt !== -1 && (paraAt === -1 || fenceAt < paraAt) ? fenceAt : paraAt === -1 ? detail.length : paraAt;
  const lead = detail.slice(0, leadAt).trim();
  const hasMore = lead.length < detail.length || lead.length > 180;

  // Supporting labels — the kind already sits in the header, the rest are
  // triage hints that don't need to clutter the default view.
  const supportLabels = kind ? finding.labels.filter((l) => l !== kind) : finding.labels;

  const where = [
    showFile ? finding.file : null,
    showLine && finding.line ? `L${finding.line}` : null,
  ]
    .filter(Boolean)
    .join(" · ");

  // File-level findings (line 0) still jump — to the whole file.
  const openLabel = finding.line
    ? `Open ${finding.file} at line ${finding.line} in the diff`
    : `Open ${finding.file} in the diff`;

  return (
    <div className={`border-y border-l-[3px] border-ink-700 ${tone.border} ${tone.bg} px-3 py-2`}>
      {/* location + classification first: where, how bad, what kind */}
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className={`shrink-0 text-2xs font-semibold uppercase tracking-wide ${tone.text}`}>
          {simpl ? "Simplification" : finding.severity}
        </span>
        {kind ? <Chip tone={FINDING_LABEL_TONE[kind] ?? "neutral"}>{kind}</Chip> : null}
        {where ? (
          onOpen ? (
            <button
              type="button"
              onClick={onOpen}
              aria-label={openLabel}
              className="focus-ring min-w-0 max-w-full rounded font-mono text-[11px] text-acc-blue hover:underline"
            >
              <span className="block truncate" title={finding.file}>
                {where}
              </span>
            </button>
          ) : (
            <span className="min-w-0 truncate font-mono text-[11px] text-txt-mid" title={finding.file}>
              {where}
            </span>
          )
        ) : onOpen ? (
          <button
            type="button"
            onClick={onOpen}
            aria-label={openLabel}
            className="focus-ring shrink-0 rounded font-mono text-[11px] text-acc-blue hover:underline"
          >
            entire file
          </button>
        ) : null}
        <span className="ml-auto flex shrink-0 items-center gap-1.5 pl-2">
          <span
            aria-hidden="true"
            className="flex h-4 w-4 items-center justify-center rounded-full bg-gradient-to-br from-orange-400 to-pink-500 text-[8px] font-bold text-[#0d1117]"
          >
            R
          </span>
          <b className="text-[11px] font-medium text-txt-hi">reviewer bot</b>
          <span aria-hidden="true" className="text-txt-faint">
            ·
          </span>
          <span className={`text-2xs ${statusTone(finding.status)}`}>{finding.status}</span>
        </span>
      </div>

      <p className="mt-1 text-[13px] font-semibold leading-snug text-txt-hi">{finding.title}</p>

      {/* Default view: the lead only, clamped. Expanded: the full detail
          (which repeats the lead), so the paragraph never renders twice. */}
      {lead && !open ? (
        <p className={`mt-0.5 text-[13px] leading-relaxed text-txt-mid ${hasMore ? "line-clamp-2" : ""}`}>
          {lead}
        </p>
      ) : null}

      {context && context.rows.length > 0 ? (
        <pre
          aria-label={`Code context around line ${finding.line} of ${finding.file}`}
          className="mt-1.5 overflow-x-auto rounded-md border border-ink-700 bg-[#0f0f13] py-1 font-mono text-[11px] leading-[18px]"
        >
          {context.rows.map((r, i) => (
            <div
              key={i}
              className={`flex ${r.anchor ? "bg-acc-blue/10" : ""}`}
            >
              <span className="w-10 shrink-0 select-none pr-2 text-right text-[10px] text-txt-faint">{r.no}</span>
              <span
                aria-hidden="true"
                className={`w-3 shrink-0 select-none ${
                  r.kind === "add" ? "text-acc-green" : r.kind === "del" ? "text-crit" : "text-transparent"
                }`}
              >
                {r.kind === "add" ? "+" : r.kind === "del" ? "−" : " "}
              </span>
              <code className="whitespace-pre pr-3 text-[#c9d1d9]">
                {highlight(r.code, langFromPath(finding.file))}
              </code>
            </div>
          ))}
        </pre>
      ) : null}

      {hasMore ? (
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          aria-expanded={open}
          aria-controls={detailId}
          className="focus-ring mt-1.5 inline-flex items-center gap-1 rounded text-2xs font-medium text-acc-blue hover:underline"
        >
          <IconChevronDown
            size={12}
            aria-hidden="true"
            className={`transition-transform ${open ? "" : "-rotate-90"}`}
          />
          {open ? "Hide details" : "Details"}
        </button>
      ) : null}

      {open ? (
        <div id={detailId}>
          {hasMore ? (
            <RichText
              text={finding.detail}
              ctx={{ filePath: finding.file, startLine: finding.line, endLine: finding.line }}
            />
          ) : null}
          {supportLabels.length > 0 ? (
            <div className="mt-1.5 flex flex-wrap gap-1.5">
              {supportLabels.map((l) => (
                <Chip key={l} tone={FINDING_LABEL_TONE[l] ?? "neutral"}>
                  {l}
                </Chip>
              ))}
            </div>
          ) : null}
          <div className="mt-1.5 font-mono text-[10px] text-txt-faint">{finding.id}</div>
        </div>
      ) : null}
    </div>
  );
}
