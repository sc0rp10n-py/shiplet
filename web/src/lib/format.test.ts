import { describe, expect, it } from "vitest";
import { bytes, duration, timeAgo } from "./format";
import { parseAnsi } from "./ansi";

const now = Date.parse("2026-05-01T12:00:00Z");
const ago = (s: number) => new Date(now - s * 1000).toISOString();

describe("format", () => {
  it("prints relative times", () => {
    expect(timeAgo(ago(3), now)).toBe("just now");
    expect(timeAgo(ago(120), now)).toMatch(/2 min/);
    expect(timeAgo(ago(7200), now)).toMatch(/2 hr/);
    expect(timeAgo(ago(86400 * 3), now)).toMatch(/3 days/);
    expect(timeAgo(null, now)).toBe("never");
  });
  it("prints sizes and durations", () => {
    expect(bytes(512)).toBe("512 B");
    expect(bytes(1536)).toBe("1.5 KB");
    expect(bytes(5 * 1024 ** 3)).toBe("5.0 GB");
    expect(duration(ago(75), new Date(now).toISOString(), now)).toBe("1m 15s");
    expect(duration(ago(9), undefined, now)).toBe("9s");
  });
});

describe("parseAnsi", () => {
  it("returns plain text untouched", () => {
    expect(parseAnsi("hello")).toEqual([{ text: "hello", cls: "" }]);
  });
  it("maps colors and resets", () => {
    const spans = parseAnsi("\x1b[31merror\x1b[0m ok \x1b[1;32mgo\x1b[0m");
    expect(spans).toEqual([
      { text: "error", cls: "ansi-31" },
      { text: " ok ", cls: "" },
      { text: "go", cls: "ansi-32 ansi-bold" },
    ]);
  });
  it("drops cursor codes", () => {
    expect(parseAnsi("a\x1b[2Kb")).toEqual([{ text: "ab", cls: "" }]);
  });
});
