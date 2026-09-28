// Finding presentation helpers (QALAMIO-73): derive a finding's kind from its
// labels and build a code-context preview from the file's parsed diff. The
// preview only ever shows rows the diff actually contains — findings anchored
// to deleted rows show those rows, and findings on file-level, collapsed, or
// out-of-diff lines get no snippet at all (never fabricated).
import type { DiffSection, ReviewFinding } from "../../types";

/** Labels that name the finding's kind; the rest are supporting chips. */
const KIND_LABELS = ["Correctness", "Performance", "Security", "Simplification"] as const;

/** First kind label on the finding, or null when unlabeled. */
export function findingKind(f: ReviewFinding): string | null {
  for (const kind of KIND_LABELS) {
    if (f.labels.includes(kind)) return kind;
  }
  return null;
}

/**
 * Simplifications are optional advice, not defects: the review pass marks
 * them "Simplification" (with "Optional") or with the Informational status.
 */
export function isSimplification(f: ReviewFinding): boolean {
  return findingKind(f) === "Simplification" || f.status === "Informational";
}

export interface ContextRow {
  kind: "add" | "del" | "ctx";
  /** Presented line number: new-file for add/ctx rows, old-file for del. */
  no: number;
  code: string;
  /** The row the finding reports. */
  anchor: boolean;
}

/** A short snippet around a finding's line, straight from the parsed diff. */
export interface FindingContext {
  rows: ContextRow[];
}

const CONTEXT_ROWS = 2;

/**
 * Rows around the finding's line, or null when the diff cannot show it: the
 * line is file-level (0), sits in a collapsed/elided range, was truncated
 * away, or its file no longer carries it. Deleted lines anchor on their
 * old-file number, mirroring the canvas anchor rules.
 */
export function findingContext(sections: DiffSection[], f: ReviewFinding): FindingContext | null {
  if (!f.line) return null;
  for (const sec of sections) {
    if (sec.type !== "rows") continue;
    const idx = sec.rows.findIndex(
      (r) => (r.type === "del" ? r.oldNo : r.newNo) === f.line,
    );
    if (idx === -1) continue;
    const rows: ContextRow[] = [];
    for (let i = Math.max(0, idx - CONTEXT_ROWS); i <= Math.min(sec.rows.length - 1, idx + CONTEXT_ROWS); i++) {
      const r = sec.rows[i];
      rows.push({
        kind: r.type,
        no: r.type === "del" ? r.oldNo : r.newNo,
        code: r.type === "add" ? r.newCode : r.type === "del" ? r.oldCode : r.newCode,
        anchor: i === idx,
      });
    }
    return { rows };
  }
  return null;
}
