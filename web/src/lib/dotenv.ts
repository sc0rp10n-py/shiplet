export interface DotenvEntry {
  key: string;
  value: string;
  line: number;
  /** An earlier line set the same key; this one wins. */
  overrides: boolean;
}
export interface DotenvResult {
  entries: DotenvEntry[];
  errors: { line: number; message: string }[];
}

const KEY = /^[A-Za-z_][A-Za-z0-9_.-]*$/;
export const PUBLIC_PREFIXES = ["NEXT_PUBLIC_", "VITE_"];
export const isPublicKey = (key: string) => PUBLIC_PREFIXES.some((p) => key.startsWith(p));

function unescapeDouble(s: string): string {
  return s.replace(/\\([nrt"\\$])/g, (_, c: string) => ({ n: "\n", r: "\r", t: "\t" })[c] ?? c);
}

/** Parses the common .env dialect: comments, `export`, quotes, multi-line double quotes, inline comments. Values are never expanded. */
export function parseDotenv(text: string): DotenvResult {
  const lines = text.replace(/\r\n?/g, "\n").split("\n");
  const entries: DotenvEntry[] = [];
  const errors: DotenvResult["errors"] = [];
  const seen = new Set<string>();

  for (let i = 0; i < lines.length; i++) {
    const raw = lines[i]!;
    const trimmed = raw.trim();
    if (trimmed === "" || trimmed.startsWith("#")) continue;
    const body = trimmed.replace(/^export\s+/, "");
    const eq = body.indexOf("=");
    if (eq < 1) {
      errors.push({ line: i + 1, message: "Expected KEY=value" });
      continue;
    }
    const key = body.slice(0, eq).trim();
    if (!KEY.test(key)) {
      errors.push({ line: i + 1, message: `"${key}" is not a valid name` });
      continue;
    }
    const afterEq = body.slice(eq + 1);
    const rest = afterEq.trimStart();
    let value: string;
    const startLine = i + 1;

    const quote = rest[0];
    if (quote === '"' || quote === "'") {
      let acc = rest.slice(1);
      let closed: number;
      for (;;) {
        closed = findClose(acc, quote);
        if (closed >= 0 || i + 1 >= lines.length) break;
        acc += "\n" + lines[++i]!;
      }
      if (closed < 0) {
        errors.push({ line: startLine, message: "Quote is never closed" });
        continue;
      }
      if (!/^\s*(#.*)?$/.test(acc.slice(closed + 1))) {
        errors.push({ line: startLine, message: "Unexpected text after the closing quote" });
        continue;
      }
      const inner = acc.slice(0, closed);
      value = quote === '"' ? unescapeDouble(inner) : inner;
    } else {
      const hash = afterEq.search(/\s#/);
      value = (hash >= 0 ? afterEq.slice(0, hash) : afterEq).trim();
    }
    entries.push({ key, value, line: startLine, overrides: seen.has(key) });
    seen.add(key);
  }
  // Keep only the last value of a duplicated key.
  const last = new Map(entries.map((e, idx) => [e.key, idx]));
  return { entries: entries.filter((e, idx) => last.get(e.key) === idx), errors };
}

function findClose(s: string, quote: string): number {
  for (let i = 0; i < s.length; i++) {
    if (s[i] === "\\" && quote === '"') i++;
    else if (s[i] === quote) return i;
  }
  return -1;
}

export const maskValue = (v: string) => (v === "" ? "(empty)" : "•".repeat(Math.min(v.length, 12)));
