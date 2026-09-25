// ---------- tiny regex tokenizer (paint-time fallback) ----------
//
// Non-WebGPU paint path for canvas diffs: when the gpu-lexer is unavailable
// (or a span slice failed verification) the canvas paints these runs instead.
// Also used by suggestion blocks in comment bodies.

export type TokKind = "plain" | "string" | "keyword" | "comment";

export interface Token {
  text: string;
  kind: TokKind;
}

// Order matters: comments before strings before keywords, so "#" inside a
// quoted string is consumed by the string alternative first.
const TOKEN_RE =
  /(\/\/[^\n]*|\/\*[\s\S]*?\*\/|#[^\n]*)|("(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|`(?:[^`\\]|\\.)*`)|\b(const|let|var|function|return|if|else|for|while|do|import|export|from|as|type|interface|class|extends|implements|new|await|async|switch|case|break|continue|default|try|catch|finally|throw|typeof|instanceof|in|of|public|private|protected|readonly|static|enum|null|undefined|true|false|this|super|void|yield)\b/g;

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
