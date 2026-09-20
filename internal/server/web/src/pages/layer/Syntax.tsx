import type { ReactNode } from "react";

// ---------- tiny deterministic regex tokenizer for diff code ----------
// Produces JSX spans directly — no raw HTML injection.

const CLS = {
  comment: "italic text-[#8b949e]",
  string: "text-[#a5d6ff]",
  keyword: "text-[#ff7b72]",
  num: "text-[#79c0ff]",
  regex: "text-[#7ee787]",
  type: "text-[#ffa657]",
} as const;

// Group order matters at each scan position:
// comments -> strings -> keywords -> numbers/booleans -> regex literals -> types.
const STR = `("(?:[^"\\\\\\n]|\\\\.)*"|'(?:[^'\\\\\\n]|\\\\.)*'|\`(?:[^\`\\\\]|\\\\.)*\`)`;
const KW = "\\b(export|const|type|function|return|interface|switch|case|import|from|new|await|async)\\b";
const NUM = "\\b(\\d+(?:\\.\\d+)?|true|false|null|undefined)\\b";
const REX = "(/(?:[^/\\\\\\n]|\\\\.)+\\/[gimsuy]*)";
const TYPE = "\\b([A-Z][A-Za-z0-9_]*)\\b";

const RE_TS = new RegExp(
  `(\\/\\*[\\s\\S]*?\\*\\/|\\/\\/[^\\n]*)|${STR}|${KW}|${NUM}|${REX}|${TYPE}`,
  "g",
);
// yml adds "#" line comments (still group 1, so group indices stay stable).
const RE_YML = new RegExp(
  `(\\/\\*[\\s\\S]*?\\*\\/|\\/\\/[^\\n]*|#[^\\n]*)|${STR}|${KW}|${NUM}|${REX}|${TYPE}`,
  "g",
);

const cache = new Map<string, ReactNode>();

/** Highlight one line of code into colored spans (cached, deterministic). */
export function highlight(raw: string, lang: string): ReactNode {
  // Defensive: a missing code cell must not crash the whole diff view.
  const code = raw ?? "";
  const key = `${lang}\u0000${code}`;
  const hit = cache.get(key);
  if (hit !== undefined) return hit;
  const re = lang === "yml" ? RE_YML : RE_TS;
  re.lastIndex = 0;
  const out: ReactNode[] = [];
  let last = 0;
  let k = 0;
  for (let m = re.exec(code); m !== null; m = re.exec(code)) {
    if (m[0].length === 0) {
      re.lastIndex += 1;
      continue;
    }
    if (m.index > last) out.push(code.slice(last, m.index));
    const cls =
      m[1] !== undefined
        ? CLS.comment
        : m[2] !== undefined
          ? CLS.string
          : m[3] !== undefined
            ? CLS.keyword
            : m[4] !== undefined
              ? CLS.num
              : m[5] !== undefined
                ? CLS.regex
                : CLS.type;
    out.push(
      <span key={k++} className={cls}>
        {m[0]}
      </span>,
    );
    last = m.index + m[0].length;
  }
  if (last < code.length) out.push(code.slice(last));
  const node: ReactNode = out;
  if (cache.size < 4096) cache.set(key, node);
  return node;
}
