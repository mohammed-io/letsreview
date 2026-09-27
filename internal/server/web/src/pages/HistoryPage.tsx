import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useProjectID, keys } from "../lib/query";
import { Chip } from "../ui/kit";
import { IconClock, IconSpinner } from "../ui/icons";
import { RichText } from "./layer/blocks";

interface HistoryComment {
  id: string;
  filePath: string;
  startLine: number;
  endLine: number;
  body: string;
}

interface ReviewRecord {
  id: string;
  sessionId: string;
  submittedAt: string;
  diffHash?: string;
  baseRef?: string;
  branch?: string;
  commentCount: number;
  comments: HistoryComment[];
}

// Review history, persisted per project in the review database
// (~/.letsreview/letsreview.db) so it survives restarts. One entry per
// submitted review, newest first.
export default function HistoryPage() {
  const projectID = useProjectID();
  const [open, setOpen] = useState<string | null>(null);

  const recordsQuery = useQuery({
    queryKey: projectID
      ? keys.reviews(projectID)
      : (["reviews", "none"] as const),
    enabled: !!projectID,
    queryFn: async (): Promise<ReviewRecord[]> => {
      const res = await fetch(`/api/projects/${projectID}/reviews`);
      if (!res.ok) throw new Error(String(res.status));
      return (await res.json()) as ReviewRecord[];
    },
  });
  const records = recordsQuery.data ?? null;
  const error = recordsQuery.isError ? String(recordsQuery.error) : null;

  return (
    <div className="h-full min-w-0 flex-1 overflow-y-auto bg-[#0d0d0f]">
      <div className="mx-auto max-w-[900px] p-6">
        <div className="flex items-center gap-3">
          <h1 className="text-[22px] font-bold text-txt-hi">Review history</h1>
          {records ? <Chip tone="neutral">{records.length}</Chip> : null}
        </div>
        <div className="mt-1 text-2xs text-txt-faint">
          Saved per project in the review database
        </div>

        {records === null && !error ? (
          <div className="mt-16 flex justify-center text-txt-faint">
            <IconSpinner size={20} className="animate-spin" />
          </div>
        ) : error ? (
          <div className="mt-16 text-center text-sm text-txt-faint">
            History unavailable ({error})
          </div>
        ) : records!.length === 0 ? (
          <div className="mt-16 flex flex-col items-center justify-center text-txt-faint">
            <IconClock size={28} />
            <div className="mt-3 text-sm">No submitted reviews yet</div>
            <div className="mt-1 text-xs">
              Submit a review from the comments page to record one here.
            </div>
          </div>
        ) : (
          <div className="mt-4 space-y-2">
            {records!.map((r) => {
              const when = new Date(r.submittedAt).toLocaleString();
              const isOpen = open === r.id;
              return (
                <div key={r.id} className="rounded-lg border border-ink-700 bg-ink-900/60">
                  <button
                    type="button"
                    onClick={() => setOpen(isOpen ? null : r.id)}
                    className="flex w-full items-center gap-2 px-3 py-2.5 text-left"
                  >
                    <span className="text-[13px] font-medium text-txt-hi">{when}</span>
                    <Chip tone="neutral">
                      {r.commentCount} {r.commentCount === 1 ? "comment" : "comments"}
                    </Chip>
                    {r.branch ? <Chip tone="neutral">{r.branch}</Chip> : null}
                    {r.baseRef ? (
                      <span className="font-mono text-2xs text-txt-faint">vs {r.baseRef}</span>
                    ) : null}
                    <span className="ml-auto text-2xs text-txt-faint">
                      {isOpen ? "hide" : "details"}
                    </span>
                  </button>
                  {isOpen ? (
                    <div className="divide-y divide-ink-700 border-t border-ink-700">
                      {r.comments.length === 0 ? (
                        <div className="px-3 py-2 text-2xs text-txt-faint">
                          No unresolved comments in this submission.
                        </div>
                      ) : (
                        r.comments.map((c) => (
                          <div key={c.id} className="px-3 py-2">
                            <div className="font-mono text-2xs text-acc-blue">
                              {c.filePath}
                              <span className="ml-2 text-txt-faint">
                                {c.startLine === 0 ? "file" : `line ${c.startLine}`}
                                {c.endLine > c.startLine ? `–${c.endLine}` : ""}
                              </span>
                            </div>
                            <RichText
                              text={c.body}
                              ctx={{
                                filePath: c.filePath,
                                startLine: c.startLine,
                                endLine: c.endLine > c.startLine ? c.endLine : c.startLine,
                              }}
                            />
                          </div>
                        ))
                      )}
                    </div>
                  ) : null}
                </div>
              );
            })}
          </div>
        )}
      </div>
    </div>
  );
}
