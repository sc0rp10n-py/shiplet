export interface AnsiSpan {
  text: string;
  /** Class names, empty for plain text. */
  cls: string;
}

// eslint-disable-next-line no-control-regex
const SGR = /\x1b\[([0-9;]*)m/g;
// eslint-disable-next-line no-control-regex
const OTHER_ESC = /\x1b\[[0-9;?]*[A-Za-ln-zA-Z]/g;

/** Turns one line with SGR color codes into spans. Other escape codes are dropped. */
export function parseAnsi(line: string): AnsiSpan[] {
  if (!line.includes("\x1b")) return [{ text: line, cls: "" }];
  const clean = line.replace(OTHER_ESC, "");
  const spans: AnsiSpan[] = [];
  let fg = "";
  let bold = false;
  let dim = false;
  let last = 0;
  const push = (text: string) => {
    if (!text) return;
    const cls = [fg, bold ? "ansi-bold" : "", dim ? "ansi-dim" : ""].filter(Boolean).join(" ");
    spans.push({ text, cls });
  };
  for (const m of clean.matchAll(SGR)) {
    push(clean.slice(last, m.index));
    last = m.index + m[0].length;
    const codes = (m[1] || "0").split(";").map(Number);
    for (const c of codes) {
      if (c === 0) { fg = ""; bold = false; dim = false; }
      else if (c === 1) bold = true;
      else if (c === 2) dim = true;
      else if (c === 22) { bold = false; dim = false; }
      else if (c === 39) fg = "";
      else if ((c >= 30 && c <= 37) || (c >= 90 && c <= 97)) fg = `ansi-${c}`;
    }
  }
  push(clean.slice(last));
  return spans.length ? spans : [{ text: "", cls: "" }];
}

// eslint-disable-next-line no-control-regex
export const stripAnsi = (s: string) => s.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, "");
