import { useSyncExternalStore } from "react";
import type { Feedback, ReviewSession } from "../types";
import { getProjectID, refreshStack } from "./api";

/**
 * The human-in-the-loop review flow, backed by the server's in-memory
 * sessions: the browser attaches to (or creates) the project's most recent
 * working-tree session, comments post to the feedback API, and Submit review
 * hands the unresolved comments to the MCP agent (the existing event flow).
 *
 * Like layer loading this kicks off during the first render — no effects.
 */

export interface ComposerState {
  filePath: string;
  /** New-file line number the comment anchors to; 0 = file-level. */
  line: number;
  fileLevel: boolean;
  /** Which pane the composer was opened from ("add" or "del" row). */
  kind: "add" | "del" | "file";
}

export interface ReviewState {
  status: "loading" | "ready" | "demo" | "error";
  session: ReviewSession | null;
  feedback: Feedback[];
  composer: ComposerState | null;
  submitting: boolean;
  lastSubmit: { commentCount: number; at: string } | null;
}

let state: ReviewState = {
  status: "loading",
  session: null,
  feedback: [],
  composer: null,
  submitting: false,
  lastSubmit: null,
};

const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

function patch(next: Partial<ReviewState>) {
  state = { ...state, ...next };
  emit();
}

// ---------- session bootstrap ----------

let bootstrapStarted = false;

async function bootstrap() {
  const projectID = await getProjectID();
  if (!projectID) {
    patch({ status: "demo" });
    return;
  }
  try {
    const res = await fetch(`/api/projects/${projectID}/sessions`);
    if (!res.ok) throw new Error(String(res.status));
    const sessions = (await res.json()) as ReviewSession[];
    // listSessions returns newest first; attach to the most recent one.
    let session = sessions[0] ?? null;
    if (!session) {
      const created = await fetch(`/api/projects/${projectID}/sessions`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ mode: "working" }),
      });
      if (!created.ok) throw new Error(String(created.status));
      session = (await created.json()) as ReviewSession;
    }
    patch({ status: "ready", session });
    await reloadFeedback(projectID, session.id);
  } catch {
    patch({ status: "error" });
  }
}

function ensureBootstrap() {
  if (bootstrapStarted) return;
  bootstrapStarted = true;
  void bootstrap();
}

async function reloadFeedback(projectID: string, sessionID: string) {
  const res = await fetch(`/api/projects/${projectID}/sessions/${sessionID}`);
  if (!res.ok) return;
  const session = (await res.json()) as { id: string; title: string; createdAt: string; feedback?: Feedback[] };
  patch({
    feedback: session.feedback ?? [],
    session: { id: session.id, title: session.title, createdAt: session.createdAt },
  });
}

// ---------- actions ----------

export function openComposer(
  filePath: string,
  line: number,
  fileLevel = false,
  kind: "add" | "del" | "file" = "add",
) {
  if (state.status !== "ready") return;
  patch({ composer: { filePath, line, fileLevel, kind } });
}

export function closeComposer() {
  patch({ composer: null });
}

export async function addComment(body: string): Promise<boolean> {
  const composer = state.composer;
  const session = state.session;
  // Keep the composer open (with the draft) when anything is off — the
  // reviewer decides whether to retry or cancel.
  if (!composer || !session || !body.trim()) return false;
  const projectID = await getProjectID();
  if (!projectID) return false;
  const res = await fetch(`/api/projects/${projectID}/sessions/${session.id}/feedback`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      filePath: composer.filePath,
      startLine: composer.line,
      endLine: composer.line,
      body: body.trim(),
    }),
  });
  if (!res.ok) return false;
  patch({ composer: null });
  await reloadFeedback(projectID, session.id);
  return true;
}

export async function resolveComment(id: string): Promise<void> {
  const session = state.session;
  if (!session) return;
  const projectID = await getProjectID();
  if (!projectID) return;
  const res = await fetch(
    `/api/projects/${projectID}/sessions/${session.id}/feedback/${id}/resolve`,
    { method: "PATCH" },
  );
  if (res.ok) await reloadFeedback(projectID, session.id);
}

export async function submitReview(): Promise<number | null> {
  const session = state.session;
  if (!session || state.submitting) return null;
  const projectID = await getProjectID();
  if (!projectID) return null;
  patch({ submitting: true });
  try {
    const res = await fetch(`/api/projects/${projectID}/sessions/${session.id}/submit-review`, {
      method: "POST",
    });
    if (!res.ok) return null;
    const json = (await res.json()) as { commentCount?: number };
    const commentCount = json.commentCount ?? 0;
    patch({ lastSubmit: { commentCount, at: new Date().toLocaleTimeString() } });
    refreshStack();
    return commentCount;
  } finally {
    patch({ submitting: false });
  }
}

// ---------- hook ----------

export function useReview(): ReviewState {
  ensureBootstrap();
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => {
        listeners.delete(cb);
      };
    },
    () => state,
    () => state,
  );
}

/** Unresolved comments for the current session (what Submit review sends). */
export function unresolvedCount(feedback: Feedback[]): number {
  return feedback.filter((f) => !f.resolved).length;
}
