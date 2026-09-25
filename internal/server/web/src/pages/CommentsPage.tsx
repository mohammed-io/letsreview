import { useState } from "react";
import {
  resolveComment,
  sendToAgent,
  submitReview,
  useAppliedNotes,
  useReview,
  useSessionStaleness,
} from "../lib/feedback";
import { useRoute, navigate } from "../router";
import { routeToHash } from "../types";
import { Chip } from "../ui/kit";
import { StaleBadge } from "../components/StaleBadge";
import { IconComment, IconSpinner } from "../ui/icons";
import { RichText } from "./layer/blocks";

// All of the reviewer's comments for this session, plus the agent gate
// ("Send to agent", single per comment or batch-selected) and the submit
// action (submit hands unresolved comments to the review agent). Apply
// notes the agent records via mark_feedback_applied surface under their
// comments through the applied-notes poll.
export default function CommentsPage() {
  useRoute(); // re-render on navigation
  const { projectID } = useRoute();
  const review = useReview();
  const appliedNotes = useAppliedNotes(review.session?.id ?? null);
  const staleness = useSessionStaleness(review.session?.id ?? null);
  const [selected, setSelected] = useState<Set<string>>(new Set());

  if (review.status === "loading") {
    return (
      <div className="flex h-full items-center justify-center text-txt-faint">
        <IconSpinner size={20} className="animate-spin" />
      </div>
    );
  }

  const feedback = review.feedback;
  const unresolved = feedback.filter((f) => !f.resolved).length;
  const noteByComment = new Map(appliedNotes.map((n) => [n.commentId, n.note ?? ""]));

  const toggle = (id: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(id)) {
        next.delete(id);
      } else {
        next.add(id);
      }
      return next;
    });
  };

  const sendIds = async (ids: string[]) => {
    if (await sendToAgent(ids)) {
      setSelected(new Set());
    }
  };

  return (
    <div className="h-full min-w-0 flex-1 overflow-y-auto bg-[#0d0d0f]">
      <div className="mx-auto max-w-[900px] p-6">
        <div className="flex items-center gap-3">
          <h1 className="text-[22px] font-bold text-txt-hi">Your comments</h1>
          <Chip tone="neutral">{feedback.length}</Chip>
          {unresolved > 0 ? <Chip tone="orange">{unresolved} unresolved</Chip> : null}
          {staleness.stale && staleness.staleness ? (
            <StaleBadge staleness={staleness.staleness} />
          ) : null}
          {selected.size > 0 ? (
            <button
              type="button"
              disabled={review.sending}
              onClick={() => void sendIds([...selected])}
              className="flex items-center gap-1.5 rounded-md border border-acc-blue/40 bg-acc-blue/10 px-2.5 py-1 text-xs font-medium text-txt-hi transition-colors hover:bg-acc-blue/20 disabled:opacity-50"
            >
              {review.sending ? <IconSpinner size={14} className="animate-spin" /> : null}
              Send selected ({selected.size})
            </button>
          ) : null}
          <button
            type="button"
            disabled={review.submitting}
            onClick={() => void submitReview()}
            className="ml-auto flex items-center gap-1.5 rounded-md border border-acc-green/40 bg-acc-green/10 px-2.5 py-1 text-xs font-medium text-txt-hi transition-colors hover:bg-acc-green/20 disabled:opacity-50"
          >
            {review.submitting ? <IconSpinner size={14} className="animate-spin" /> : null}
            Submit review
          </button>
        </div>
        {review.lastSent ? (
          <div className="mt-1 text-2xs text-acc-blue">
            Sent {review.lastSent.commentCount} comment
            {review.lastSent.commentCount === 1 ? "" : "s"} to the agent at {review.lastSent.at}
          </div>
        ) : null}
        {review.lastSubmit ? (
          <div className="mt-1 text-2xs text-txt-faint">
            Last submitted at {review.lastSubmit.at} · {review.lastSubmit.commentCount} comments
            sent to the agent
          </div>
        ) : null}

        {feedback.length === 0 ? (
          <div className="mt-16 flex flex-col items-center justify-center text-txt-faint">
            <IconComment size={28} />
            <div className="mt-3 text-sm">No comments yet</div>
            <div className="mt-1 text-xs">
              Click a diff line in the{" "}
              <button
                type="button"
                className="text-acc-blue underline underline-offset-2"
                onClick={() => navigate(routeToHash({ name: "files", projectID }))}
              >
                files view
              </button>{" "}
              to add one.
            </div>
          </div>
        ) : (
          <div className="mt-4 divide-y divide-ink-700 rounded-lg border border-ink-700">
            {feedback.map((f) => (
              <div key={f.id} className="px-3 py-2.5">
                <div className="flex items-center gap-2">
                  <span className="font-mono text-2xs text-acc-blue">{f.filePath}</span>
                  <span className="font-mono text-2xs text-txt-faint">
                    {f.startLine === 0 ? "file" : `line ${f.startLine}`}
                    {f.endLine > f.startLine ? `–${f.endLine}` : ""}
                  </span>
                  {f.resolved ? (
                    <Chip tone="green">Resolved ✓</Chip>
                  ) : f.sentAt ? (
                    <Chip tone="blue">Sent to agent ✓</Chip>
                  ) : (
                    <label className="flex cursor-pointer items-center gap-1 text-[10px] text-txt-mid">
                      <input
                        type="checkbox"
                        checked={selected.has(f.id)}
                        onChange={() => toggle(f.id)}
                        className="h-3 w-3 accent-acc-blue"
                      />
                      select
                    </label>
                  )}
                  <span className="flex-1" />
                  {!f.resolved && !f.sentAt ? (
                    <button
                      type="button"
                      disabled={review.sending}
                      onClick={() => void sendIds([f.id])}
                      className="rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi disabled:opacity-50"
                    >
                      Send to agent
                    </button>
                  ) : null}
                  {!f.resolved ? (
                    <button
                      type="button"
                      onClick={() => void resolveComment(f.id)}
                      className="rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
                    >
                      Resolve
                    </button>
                  ) : null}
                </div>
                <div className="mt-1">
                  <RichText
                    text={f.body}
                    ctx={{
                      filePath: f.filePath,
                      startLine: f.startLine,
                      endLine: f.endLine > f.startLine ? f.endLine : f.startLine,
                    }}
                  />
                </div>
                {noteByComment.has(f.id) ? (
                  <div className="mt-1 border-l-2 border-acc-blue/40 pl-2 text-2xs text-acc-blue">
                    Applied by agent{noteByComment.get(f.id) ? `: ${noteByComment.get(f.id)}` : ""}
                  </div>
                ) : null}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
