import type { ReactNode } from "react";
import { useGpuLine, type SideName } from "../../lib/gpu-highlight";

// ---------- tiny regex tokenizer (JSX spans only, no raw HTML) ----------

type TokKind = "plain" | "string" | "keyword" | "comment";

interface Token {
  text: string;
  kind: TokKind;
}

// Order matters: comments before strings before keywords, so "#" inside a
// quoted string is consumed by the string alternative first.
const TOKEN_RE =
  /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|#[^\n]*)|("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|`(?:[^`\\]|\\.)*`)|\b(const|let|var|function|return|if|else|for|while|do|import|export|from|as|type|interface|class|extends|implements|new|await|async|switch|case|break|continue|default|try|catch|finally|throw|typeof|instanceof|in|of|public|private|protected|readonly|static|enum|null|undefined|true|false|this|super|void|yield)\b/g;

const KIND_CLASS: Record<TokKind, string> = {
  plain: "",
  string: "text-[#a5d6ff]",
  keyword: "text-[#ff7b72]",
  comment: "text-[#8b949e]",
};

const cache = new Map<string, Token[]>();

export function tokenize(code: string): Token[] {
  const hit = cache.get(code);
  if (hit) return hit;
  const tokens: Token[] = [];
  let last = 0;
  TOKEN_RE.lastIndex = 0;
  for (let m = TOKEN_RE.exec(code); m !== null; m = TOKEN_RE.exec(code)) {
    if (m.index > last) tokens.push({ text: code.slice(last, m.index), kind: "plain" });
    const kind: TokKind = m[1] ? "comment" : m[2] ? "string" : "keyword";
    tokens.push({ text: m[0], kind });
    last = m.index + m[0].length;
  }
  if (last < code.length) tokens.push({ text: code.slice(last), kind: "plain" });
  if (cache.size < 4096) cache.set(code, tokens);
  return tokens;
}

/** Split text into runs, wrapping whitespace in a highlight span when asked. */
function renderText(text: string, highlightWs: boolean, key: string): ReactNode[] {
  if (!highlightWs) return [text];
  const out: ReactNode[] = [];
  const re = /[ \t]+/g;
  let last = 0;
  let i = 0;
  for (let m = re.exec(text); m !== null; m = re.exec(text)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    out.push(
      <span key={`${key}-${i++}`} className="bg-[#2a2a35]">
        {m[0]}
      </span>,
    );
    last = m.index + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

export function Code({
  code,
  highlightWs = false,
  side,
  no,
}: {
  code: string;
  highlightWs?: boolean;
  side?: SideName;
  no?: number;
}) {
  // Hook runs unconditionally; whitespace mode ignores the GPU result —
  // whitespace-only files don't benefit from semantic highlighting.
  const gpu = useGpuLine(side, no, code);
  if (code.length === 0) return null;
  if (!highlightWs && gpu) return <>{gpu}</>;
  const tokens = tokenize(code);
  return (
    <>
      {tokens.map((t, i) => (
        <span key={i} className={KIND_CLASS[t.kind]}>
          {renderText(t.text, highlightWs, String(i))}
        </span>
      ))}
    </>
  );
}
