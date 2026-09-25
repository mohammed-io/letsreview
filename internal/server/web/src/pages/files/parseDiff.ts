// Client-side unified-diff parser. The server ships each file's raw
// `diff` string; this port of the old Go section builder turns it into the
// render sections the diff components consume: inter-hunk gaps and long
// context runs collapse to bars, and a 900-row cap bounds rendering per
// file. Line numbering must match the server's old parser exactly —
// comments and findings anchor to these numbers.
import type { DiffRow, DiffSection } from "../../types";

const CONTEXT_RUN = 8;
const MAX_ROWS = 900;

interface ParsedRow {
  kind: "ctx" | "add" | "del";
  oldNo: number;
  newNo: number;
  text: string;
}

interface ParsedHunk {
  oldStart: number;
  oldCount: number;
  newStart: number;
  newCount: number;
  rows: ParsedRow[];
}

const HUNK_RE = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/;

function parseHunks(diff: string): ParsedHunk[] {
  const hunks: ParsedHunk[] = [];
  let cur: ParsedHunk | null = null;
  let oldNo = 0;
  let newNo = 0;
  for (const line of diff.split("\n")) {
    const m = HUNK_RE.exec(line);
    if (m) {
      oldNo = Number(m[1]);
      newNo = Number(m[3]);
      cur = {
        oldStart: oldNo,
        oldCount: m[2] === undefined ? 1 : Number(m[2]),
        newStart: newNo,
        newCount: m[4] === undefined ? 1 : Number(m[4]),
        rows: [],
      };
      hunks.push(cur);
      continue;
    }
    if (!cur) continue;
    if (line.startsWith("@@") || line.startsWith("diff --git ") || line.startsWith("--- ") || line.startsWith("+++ ")) {
      // A later file's headers never appear inside one file's diff string,
      // but guard the hunk body anyway.
      if (line.startsWith("@@")) continue;
      continue;
    }
    if (line.startsWith("+")) {
      cur.rows.push({ kind: "add", oldNo: 0, newNo, text: line.slice(1) });
      newNo++;
    } else if (line.startsWith("-")) {
      cur.rows.push({ kind: "del", oldNo, newNo: 0, text: line.slice(1) });
      oldNo++;
    } else if (line.startsWith(" ") || line === "") {
      cur.rows.push({ kind: "ctx", oldNo, newNo, text: line.slice(1) });
      oldNo++;
      newNo++;
    }
    // "\ No newline at end of file" and unknown prefixes are skipped.
  }
  return hunks;
}

/**
 * Build render sections from a file's raw unified diff: collapsed bars
 * between hunks, context runs chunked at 8 with collapsed bars between
 * chunks, and a hard 900-row cap (the overflow becomes one trailing
 * collapsed bar — mirroring the previous server-side builder).
 */
export function parseUnifiedDiff(diff: string): DiffSection[] {
  if (!diff) return [];
  const hunks = parseHunks(diff);
  if (hunks.length === 0) return [];

  const sections: DiffSection[] = [];
  let rendered = 0;
  let truncated = false;
  let prevOldEnd = 0;
  let prevNewEnd = 0;

  const flushCtx = (run: ParsedRow[]) => {
    if (run.length === 0) return;
    if (run[0].kind === "ctx") {
      let k = 0;
      while (k < run.length) {
        const end = Math.min(k + CONTEXT_RUN, run.length);
        const rows: DiffRow[] = run.slice(k, end).map((r) => ({
          type: "ctx",
          oldNo: r.oldNo,
          newNo: r.newNo,
          oldCode: r.text,
          newCode: r.text,
        }));
        sections.push({ type: "rows", rows });
        k = end;
        if (k < run.length) {
          sections.push({ type: "collapsed", count: Math.min(run.length - k, CONTEXT_RUN) });
        }
      }
    } else {
      const rows: DiffRow[] = run.map((r) =>
        r.kind === "add"
          ? { type: "add", newNo: r.newNo, newCode: r.text }
          : { type: "del", oldNo: r.oldNo, oldCode: r.text },
      );
      sections.push({ type: "rows", rows });
    }
    rendered += run.length;
  };

  for (const [hi, h] of hunks.entries()) {
    if (hi > 0) {
      let gap = Math.max(0, h.oldStart - prevOldEnd);
      const gapN = Math.max(0, h.newStart - prevNewEnd);
      if (gapN > gap) gap = gapN;
      if (gap > 0) sections.push({ type: "collapsed", count: gap });
    }
    let run: ParsedRow[] = [];
    for (const row of h.rows) {
      if (rendered >= MAX_ROWS) {
        truncated = true;
        break;
      }
      if (run.length > 0 && run[run.length - 1].kind !== row.kind && (row.kind === "ctx" || run[0].kind === "ctx")) {
        flushCtx(run);
        run = [];
      }
      run.push(row);
    }
    flushCtx(run);
    if (truncated) break;
    prevOldEnd = h.oldStart + h.oldCount;
    prevNewEnd = h.newStart + h.newCount;
  }
  if (truncated) {
    const remaining = Math.max(1, hunks.reduce((n, h) => n + h.rows.filter((r) => r.kind !== "ctx").length, 0) - rendered);
    if (remaining > 0) sections.push({ type: "collapsed", count: remaining });
  }
  return sections;
}
