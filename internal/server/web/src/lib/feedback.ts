import { useSyncExternalStore } from "react";
import { useQuery } from "@tanstack/react-query";
import type { Feedback, ReviewSession } from "../types";
import { getProjectID, refreshStack } from "./api";
import { keys, queryClient, useProjectID } from "./query";

/**
 * The human-in-the-loop review flow via TanStack Query. Session bootstrap
 * (attach to the most recent working-tree session, creating one when the
 * project has none) and per-session feedback are cached queries; posting,
 * resolving, and submitting invalidate the feedback query so every diff
 * card, the header, and the sidebar update together. The comment composer
 * itself is local UI state (no server round-trip until save).
 */

export interface ComposerState {
  filePath: string;
  /** New-file line number the comment anchors to; 0 = file-level. */
  line: number;
  /** Last line of the anchored range (== line for single-line comments). */
  endLine: number;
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
  sending: boolean;
  lastSent: { commentCount: number; at: string } | null;
}

// ---------- local UI state (composer, submit progress) ----------

interface LocalState {
  composer: ComposerState | null;
  submitting: boolean;
  lastSubmit: { commentCount: number; at: string } | null;
  sending: boolean;
  lastSent: { commentCount: number; at: string } | null;
}

let local: LocalState = {
  composer: null,
  submitting: false,
  lastSubmit: null,
  sending: false,
  lastSent: null,
};
const localListeners = new Set<() => void>();

function patchLocal(next: Partial<LocalState>) {
  local = { ...local, ...next };
  for (const l of localListeners) l();
}

function useLocal(): LocalState {
  return useSyncExternalStore(
    (cb) => {
      localListeners.add(cb);
      return () => {
        localListeners.delete(cb);
      };
    },
    () => local,
    () => local,
  );
}

// ---------- session + feedback queries ----------

async function listOrCreateSession(projectID: string): Promise<ReviewSession[]> {
  const res = await fetch(`/api/projects/${projectID}/sessions`);
  if (!res.ok) throw new Error(String(res.status));
  const sessions = (await res.json()) as ReviewSession[];
  // listSessions returns newest first; attach to the most recent one.
  if (sessions[0]) return sessions;
  const created = await fetch(`/api/projects/${projectID}/sessions`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ mode: "working" }),
  });
  if (!created.ok) throw new Error(String(created.status));
  const session = (await created.json()) as ReviewSession;
  return [session];
}

async function fetchFeedback(
  projectID: string,
  sessionID: string,
): Promise<Feedback[]> {
  const res = await fetch(
    `/api/projects/${projectID}/sessions/${sessionID}`,
  );
  if (!res.ok) throw new Error(String(res.status));
  const session = (await res.json()) as {
    id: string;
    title: string;
    createdAt: string;
    feedback?: Feedback[];
  };
  return session.feedback ?? [];
}

function activeSession(
  sessions: ReviewSession[] | undefined,
): ReviewSession | null {
  return sessions?.[0] ?? null;
}

// ---------- actions ----------

export function openComposer(
  filePath: string,
  line: number,
  fileLevel = false,
  kind: "add" | "del" | "file" = "add",
  endLine = line,
) {
  if (!queryClient.getQueryData(keys.sessions(projectIDFromCache() ?? "")))
    return;
  patchLocal({ composer: { filePath, line, endLine, fileLevel, kind } });
}

function projectIDFromCache(): string | null {
  const m = window.location.hash.match(/^#\/project\/([^/?]+)/);
  return m ? m[1] : null;
}

export function closeComposer() {
  patchLocal({ composer: null });
}

export async function addComment(body: string): Promise<boolean> {
  const composer = local.composer;
  // Keep the composer open (with the draft) when anything is off — the
  // reviewer decides whether to retry or cancel.
  if (!composer || !body.trim()) return false;
  const projectID = await getProjectID();
  if (!projectID) return false;
  const sessions =
    queryClient.getQueryData<ReviewSession[]>(keys.sessions(projectID)) ?? [];
  const session = activeSession(sessions);
  if (!session) return false;
  const res = await fetch(
    `/api/projects/${projectID}/sessions/${session.id}/feedback`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        filePath: composer.filePath,
        startLine: composer.line,
        endLine: composer.endLine > composer.line ? composer.endLine : composer.line,
        body: body.trim(),
      }),
    },
  );
  if (!res.ok) return false;
  patchLocal({ composer: null });
  await queryClient.invalidateQueries({
    queryKey: keys.feedback(projectID, session.id),
  });
  return true;
}

export async function resolveComment(id: string): Promise<void> {
  const projectID = await getProjectID();
  if (!projectID) return;
  const sessions =
    queryClient.getQueryData<ReviewSession[]>(keys.sessions(projectID)) ?? [];
  const session = activeSession(sessions);
  if (!session) return;
  const res = await fetch(
    `/api/projects/${projectID}/sessions/${session.id}/feedback/${id}/resolve`,
    { method: "PATCH" },
  );
  if (res.ok) {
    await queryClient.invalidateQueries({
      queryKey: keys.feedback(projectID, session.id),
    });
  }
}

/**
 * Send comments to the review agent ("Send to agent" gate). The server
 * stamps each comment with sentAt (the gate get_feedback reads) and skips
 * already-sent or resolved ones; the returned count is what actually went.
 */
export async function sendToAgent(ids: string[]): Promise<boolean> {
  const projectID = await getProjectID();
  if (!projectID || ids.length === 0 || local.sending) return false;
  const sessions =
    queryClient.getQueryData<ReviewSession[]>(keys.sessions(projectID)) ?? [];
  const session = activeSession(sessions);
  if (!session) return false;
  patchLocal({ sending: true });
  try {
    const res = await fetch(
      `/api/projects/${projectID}/sessions/${session.id}/feedback/send-to-agent`,
      {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ commentIds: ids }),
      },
    );
    if (!res.ok) return false;
    const json = (await res.json()) as { commentCount?: number };
    const commentCount = json.commentCount ?? 0;
    if (commentCount > 0) {
      patchLocal({
        lastSent: { commentCount, at: new Date().toLocaleTimeString() },
      });
    }
    await queryClient.invalidateQueries({
      queryKey: keys.feedback(projectID, session.id),
    });
    return true;
  } finally {
    patchLocal({ sending: false });
  }
}

export async function submitReview(): Promise<number | null> {
  const projectID = await getProjectID();
  if (!projectID || local.submitting) return null;
  const sessions =
    queryClient.getQueryData<ReviewSession[]>(keys.sessions(projectID)) ?? [];
  const session = activeSession(sessions);
  if (!session) return null;
  patchLocal({ submitting: true });
  try {
    const res = await fetch(
      `/api/projects/${projectID}/sessions/${session.id}/submit-review`,
      { method: "POST" },
    );
    if (!res.ok) return null;
    const json = (await res.json()) as { commentCount?: number };
    const commentCount = json.commentCount ?? 0;
    patchLocal({
      lastSubmit: { commentCount, at: new Date().toLocaleTimeString() },
    });
    refreshStack();
    return commentCount;
  } finally {
    patchLocal({ submitting: false });
  }
}

// ---------- hook ----------

export function useReview(): ReviewState {
  const projectID = useProjectID();
  const ui = useLocal();
  const sessionsQuery = useQuery({
    queryKey: projectID
      ? keys.sessions(projectID)
      : (["sessions", "none"] as const),
    enabled: !!projectID,
    staleTime: Infinity,
    queryFn: () => listOrCreateSession(projectID!),
  });
  const session = projectID ? activeSession(sessionsQuery.data) : null;
  const feedbackQuery = useQuery({
    queryKey:
      projectID && session
        ? keys.feedback(projectID, session.id)
        : (["feedback", "none"] as const),
    enabled: !!projectID && !!session,
    queryFn: () => fetchFeedback(projectID!, session!.id),
    // The agent resolves comments out-of-band (resolve_feedback /
    // mark_feedback_applied); poll with the app's 2s cadence so resolved
    // chips and the unresolved count keep up without a reload.
    refetchInterval: 2000,
  });
  if (!projectID) {
    return {
      status: "demo",
      session: null,
      feedback: [],
      composer: null,
      submitting: false,
      lastSubmit: null,
      sending: false,
      lastSent: null,
    };
  }
  if (sessionsQuery.isPending || (session && feedbackQuery.isPending)) {
    return {
      status: "loading",
      session: null,
      feedback: [],
      composer: ui.composer,
      submitting: ui.submitting,
      lastSubmit: ui.lastSubmit,
      sending: ui.sending,
      lastSent: ui.lastSent,
    };
  }
  if (sessionsQuery.isError || feedbackQuery.isError) {
    return {
      status: "error",
      session,
      feedback: [],
      composer: ui.composer,
      submitting: ui.submitting,
      lastSubmit: ui.lastSubmit,
      sending: ui.sending,
      lastSent: ui.lastSent,
    };
  }
  return {
    status: "ready",
    session,
    feedback: session ? (feedbackQuery.data ?? []) : [],
    composer: ui.composer,
    submitting: ui.submitting,
    lastSubmit: ui.lastSubmit,
    sending: ui.sending,
    lastSent: ui.lastSent,
  };
}

/** Unresolved comments for the current session (what Submit review sends). */
export function unresolvedCount(feedback: Feedback[]): number {
  return feedback.filter((f) => !f.resolved).length;
}

/** One recorded apply note from the review agent (feedback_applied event). */
export interface AppliedNote {
  commentId: string;
  note?: string;
  seq: number;
  appliedAt: string;
}

/**
 * The session's agent apply notes, polled every 2s like the rest of the
 * live review state: keyed by comment id so comment feeds can render
 * "applied by agent: <note>" without extra wiring.
 */
export function useAppliedNotes(sessionID: string | null): AppliedNote[] {
  const projectID = useProjectID();
  const appliedQuery = useQuery({
    queryKey:
      projectID && sessionID
        ? keys.applied(projectID, sessionID)
        : (["feedback-applied", "none"] as const),
    enabled: !!projectID && !!sessionID,
    queryFn: async () => {
      const res = await fetch(
        `/api/projects/${projectID}/sessions/${sessionID}/feedback/applied`,
      );
      if (!res.ok) throw new Error(String(res.status));
      return (await res.json()) as AppliedNote[];
    },
    refetchInterval: 2000,
  });
  return appliedQuery.data ?? [];
}

// ---------- session staleness ----------

/** The session's staleness verdict, as the feedback API serves it. */
export type Staleness = "fresh" | "diff_changed" | "superseded";

/**
 * The stale reason in reviewer-readable words, shared by the badges on
 * the comments page and in the header. Fresh sessions never call this.
 */
export function stalenessReasonText(staleness: Staleness): string {
  switch (staleness) {
    case "diff_changed":
      return "The diff changed since this review — comments and line anchors may be off.";
    case "superseded":
      return "A newer review exists for this project — this session's output is superseded.";
    default:
      return "";
  }
}

export interface SessionStaleness {
  /** Raw verdict from the server, null until the first poll lands. */
  staleness: Staleness | null;
  stale: boolean;
}

/**
 * The active session's staleness verdict, polled every 2s from the same
 * feedback-pending endpoint the MCP get_feedback tool reads. One
 * server-computed verdict (StalenessFor) backs both this badge and the
 * agent payloads, so the UI and the agent can never disagree.
 */
export function useSessionStaleness(sessionID: string | null): SessionStaleness {
  const projectID = useProjectID();
  const stalenessQuery = useQuery({
    queryKey:
      projectID && sessionID
        ? keys.staleness(projectID, sessionID)
        : (["staleness", "none"] as const),
    enabled: !!projectID && !!sessionID,
    queryFn: async () => {
      const res = await fetch(
        `/api/projects/${projectID}/sessions/${sessionID}/feedback/pending`,
      );
      if (!res.ok) throw new Error(String(res.status));
      return (await res.json()) as { staleness?: Staleness };
    },
    refetchInterval: 2000,
  });
  const staleness = stalenessQuery.data?.staleness ?? null;
  return {
    staleness,
    stale: staleness === "diff_changed" || staleness === "superseded",
  };
}
