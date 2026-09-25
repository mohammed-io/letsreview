// Dev-only synthetic big-diff fixture for the canvas renderer, enabled with
// a `?bigdiff[=<lines>]` param in the hash (e.g. #/project/<id>/files?bigdiff
// or #/files?bigdiff=50000). Generates a deterministic ~N-row unified diff
// in memory — no new deps, no network, no changes to the data layer. Absent
// the param this module is inert.
import type { LayerFile } from "../../types";

/**
 * Perf-harness gate: true when the current hash carries the bigdiff fixture
 * param. The performance marks/counter in the canvas renderer run only in
 * this mode, so normal usage never pays for instrumentation.
 */
export const BIGDIFF_MODE = new URLSearchParams(
  window.location.hash.split("?")[1] ?? "",
).has("bigdiff");

/** Small deterministic LCG so the fixture is byte-stable across runs. */
function lcg(seed: number): () => number {
  let s = seed >>> 0;
  return () => {
    s = (s * 1664525 + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

function sampleLine(rnd: () => number, i: number): string {
  const roll = rnd();
  if (roll < 0.04) {
    // long tail: exercises horizontal canvas overflow
    return `// long line ${i} ${"x".repeat(120 + Math.floor(rnd() * 380))}`;
  }
  if (roll < 0.06) return `\treturn indentTab${i}(${i});`;
  if (roll < 0.1) return "";
  const len = 8 + Math.floor(rnd() * 90);
  const words = "const return if else function value error defer handler".split(" ");
  let out = "";
  for (let w = 0; w < len / 8; w++) out += `${words[Math.floor(rnd() * words.length)]} `;
  return `${out}${i}`;
}

/**
 * Synthetic changed-file list when the current hash carries `?bigdiff`.
 * One 50k-row file by default; `?bigdiff=20000` scales the row count.
 */
export function bigDiffFiles(): LayerFile[] | null {
  const qi = window.location.hash.indexOf("?");
  if (qi === -1) return null;
  const raw = new URLSearchParams(window.location.hash.slice(qi + 1)).get("bigdiff");
  if (raw === null) return null;
  const requested = Number.parseInt(raw, 10);
  const targetRows = Number.isFinite(requested) && requested > 0 ? Math.min(requested, 200000) : 50000;

  if (BIGDIFF_MODE) performance.mark("bigdiff:gen-start");

  const rnd = lcg(20260926);
  const lines: string[] = [];
  let oldNo = 1;
  let newNo = 1;
  let added = 0;
  let deleted = 0;
  let produced = 0;

  while (produced < targetRows) {
    // One hunk: ctx / add / ctx / del / ctx with varied lengths.
    const hunk: string[] = [];
    const hOld = oldNo;
    const hNew = newNo;
    const push = (prefix: "-" | "+" | " ") => {
      const body = sampleLine(rnd, produced);
      hunk.push(prefix + body);
      produced++;
      if (prefix === " ") {
        oldNo++;
        newNo++;
      } else if (prefix === "+") {
        added++;
        newNo++;
      } else {
        deleted++;
        oldNo++;
      }
    };
    for (let i = 0; i < 20 && produced < targetRows; i++) push(" ");
    for (let i = 0; i < 12 && produced < targetRows; i++) push("+");
    for (let i = 0; i < 6 && produced < targetRows; i++) push(" ");
    for (let i = 0; i < 12 && produced < targetRows; i++) push("-");
    for (let i = 0; i < 20 && produced < targetRows; i++) push(" ");
    lines.push(`@@ -${hOld},${oldNo - hOld} +${hNew},${newNo - hNew} @@`);
    lines.push(...hunk);
    // inter-hunk gap: unmodified lines the renderer collapses to a bar
    const gap = 40 + Math.floor(rnd() * 200);
    oldNo += gap;
    newNo += gap;
  }

  const diff = [
    "diff --git a/synthetic/big-diff.go b/synthetic/big-diff.go",
    "--- a/synthetic/big-diff.go",
    "+++ b/synthetic/big-diff.go",
    ...lines,
  ].join("\n");

  if (BIGDIFF_MODE) {
    try {
      performance.mark("bigdiff:generated");
      performance.measure("bigdiff:generate", "bigdiff:gen-start", "bigdiff:generated");
    } catch {
      // instrumentation only
    }
  }

  const file: LayerFile = {
    path: "synthetic/big-diff.go",
    lang: "go",
    status: "modified",
    added,
    deleted,
    summary: `Synthetic ${produced}-row diff for canvas scroll/perf testing (?bigdiff)`,
    diff,
  };
  return [file];
}
