import { resolveComment, submitReview, useReview } from "../lib/feedback";
import { useRoute, navigate } from "../router";
import { routeToHash } from "../types";
import { Chip } from "../ui/kit";
import { IconComment, IconSpinner } from "../ui/icons";
import { RichText } from "./layer/DiffRow";

// All of the reviewer's comments for this session, plus the submit action
// (submit hands unresolved comments to the review agent).
export default function CommentsPage() {
  useRoute(); // re-render on navigation
  const { projectID } = useRoute();
  const review = useReview();

  if (review.status === "loading") {
    return (
      <div className="flex h-full items-center justify-center text-txt-faint">
        <IconSpinner size={20} className="animate-spin" />
      </div>
    );
  }

  const feedback = review.feedback;
  const unresolved = feedback.filter((f) => !f.resolved).length;

  return (
    <div className="h-full min-w-0 flex-1 overflow-y-auto bg-[#0d0d0f]">
      <div className="mx-auto max-w-[900px] p-6">
        <div className="flex items-center gap-3">
          <h1 className="text-[22px] font-bold text-txt-hi">Your comments</h1>
          <Chip tone="neutral">{feedback.length}</Chip>
          {unresolved > 0 ? <Chip tone="orange">{unresolved} unresolved</Chip> : null}
          <button
            type="button"
            onClick={() => void submitReview()}
            disabled={review.submitting || unresolved === 0}
            title="Send unresolved comments to the review agent"
            className="ml-auto flex h-8 items-center gap-2 rounded-lg border border-acc-green/60 px-3 text-sm font-medium text-acc-green transition-colors hover:bg-acc-green/10 disabled:pointer-events-none disabled:opacity-40"
          >
            {review.submitting ? <IconSpinner size={14} className="animate-spin" /> : null}
            Submit review
          </button>
        </div>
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
                  ) : (
                    <button
                      type="button"
                      onClick={() => void resolveComment(f.id)}
                      className="ml-auto rounded border border-ink-500 px-1.5 py-px text-[10px] text-txt-mid transition-colors hover:bg-ink-700 hover:text-txt-hi"
                    >
                      Resolve
                    </button>
                  )}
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
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
