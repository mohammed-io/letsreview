import { useState } from "react";
import { Popover } from "../ui/kit";
import { useStack } from "../lib/api";
import {
  submitReview,
  unresolvedCount,
  useReview,
  useSessionStaleness,
} from "../lib/feedback";
import { StaleBadge } from "./StaleBadge";
import { IconChevronDown, IconCode, IconGitMerge, IconGitPr } from "../ui/icons";

/**
 * The header identity strip. The PR card is filled from the live stack
 * (repo, branch, file count); the merge chrome from the CodeRabbit clone is
 * replaced by the real letsreview flow: submit the session's unresolved
 * comments to the MCP agent.
 */
export default function Header() {
  const entry = useStack();
  const review = useReview();
  const staleness = useSessionStaleness(review.session?.id ?? null);
  const [menuOpen, setMenuOpen] = useState(false);
  const pr = entry.status === "ready" ? entry.stack.pr : undefined;
  const pending = unresolvedCount(review.feedback);
  const resolved = review.feedback.length - pending;

  const onSubmit = () => {
    setMenuOpen(false);
    void submitReview();
  };

  return (
    <header className="flex h-16 shrink-0 items-center justify-between gap-4 border-b border-ink-700 bg-ink-950 px-4">
      <div className="flex min-w-0 items-center gap-3">
        <span className="inline-flex shrink-0 items-center gap-1.5 rounded-md bg-acc-green px-2 py-1 text-xs font-semibold text-[#0d1117]">
          <IconGitPr size={13} />
          {pr?.state ?? "…"}
        </span>
        <div className="min-w-0">
          <div className="truncate text-[15px] font-semibold text-txt-hi">
            {pr?.title ?? "Loading review…"}
          </div>
          <div className="mt-0.5 flex items-center gap-1.5 whitespace-nowrap text-2xs text-txt-faint">
            <IconGitMerge size={12} className="shrink-0" />
            <span className="text-txt-mid">{pr?.repo ?? ""}</span>
            <span>·</span>
            <span>{pr?.totalFiles ?? 0} files</span>
            <span>·</span>
            <IconCode size={12} className="shrink-0" />
            <span className="text-txt-mid">{pr?.branch ?? ""}</span>
            <span>·</span>
            <span className="truncate">
              Stack: {pr?.stackTitle ?? ""}
              {entry.status === "ready" && entry.source === "demo" ? " (demo)" : ""}
            </span>
          </div>
        </div>
      </div>

      <div className="flex shrink-0 items-center gap-2">
        {staleness.stale && staleness.staleness ? (
          <StaleBadge staleness={staleness.staleness} />
        ) : null}
        <span
          title={`${pending} unresolved comments will be sent to the review agent`}
          className="flex h-8 items-center gap-1.5 rounded-md border border-ink-500 px-3 text-sm text-txt-mid"
        >
          {pending} unresolved
          {resolved > 0 ? (
            <span className="text-2xs text-acc-green">· {resolved} resolved</span>
          ) : null}
        </span>

        <Popover
          align="right"
          width={300}
          button={(_open, toggle) => (
            <button
              onClick={toggle}
              className="focus-ring flex h-8 items-center gap-1.5 rounded-md border border-acc-green/60 px-3 text-sm font-medium text-acc-green hover:bg-acc-green/10"
            >
              Submit review
              <IconChevronDown size={14} className="text-txt-faint" />
            </button>
          )}
        >
          {() => (
            <div className="p-2.5">
              <div className="text-sm font-semibold text-txt-hi">Submit review</div>
              <p className="mt-1 text-sm text-txt-lo">
                Sends the {pending} unresolved comment{pending === 1 ? "" : "s"} to
                the MCP review agent. Resolved comments are left out.
              </p>
              {review.lastSubmit ? (
                <p className="mt-2 text-2xs text-acc-green">
                  Last submitted {review.lastSubmit.at} · {review.lastSubmit.commentCount}{" "}
                  comment{review.lastSubmit.commentCount === 1 ? "" : "s"}
                </p>
              ) : null}
              {review.status === "demo" ? (
                <p className="mt-2 text-2xs text-major">
                  Demo mode — start letsreview against a repository to review.
                </p>
              ) : null}
              <div className="mt-3 flex items-center gap-1.5">
                <button
                  onClick={onSubmit}
                  disabled={review.submitting || review.status !== "ready"}
                  className="focus-ring h-7 rounded-md border border-acc-green/60 px-2.5 text-xs font-medium text-acc-green hover:bg-acc-green/10 disabled:pointer-events-none disabled:opacity-40"
                >
                  {review.submitting ? "Submitting…" : "Submit review"}
                </button>
              </div>
            </div>
          )}
        </Popover>
      </div>
    </header>
  );
}
