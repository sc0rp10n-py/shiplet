import { describe, expect, it } from "vitest";
import { isPublicKey, maskValue, parseDotenv } from "./dotenv";

const kv = (text: string) => Object.fromEntries(parseDotenv(text).entries.map((e) => [e.key, e.value]));

describe("parseDotenv", () => {
  it("reads plain pairs, skips blanks and comments", () => {
    expect(kv("A=1\n\n# note\nB = two words \n")).toEqual({ A: "1", B: "two words" });
  });
  it("accepts export and CRLF", () => {
    expect(kv("export A=1\r\nB=2\r\n")).toEqual({ A: "1", B: "2" });
  });
  it("handles quotes and escapes", () => {
    expect(kv('A="x y"\nB=\'a\\nb\'\nC="a\\nb"\nD="say \\"hi\\""')).toEqual({
      A: "x y", B: "a\\nb", C: "a\nb", D: 'say "hi"',
    });
  });
  it("supports multi-line double quoted values", () => {
    const r = parseDotenv('KEY="-----BEGIN-----\nabc\n-----END-----"\nNEXT=1');
    expect(r.errors).toEqual([]);
    expect(r.entries[0]?.value).toBe("-----BEGIN-----\nabc\n-----END-----");
    expect(r.entries[1]).toMatchObject({ key: "NEXT", line: 4 });
  });
  it("strips inline comments only after whitespace", () => {
    expect(kv("A=1 # why\nB=http://x/#frag\nC=\"a # b\"")).toEqual({ A: "1", B: "http://x/#frag", C: "a # b" });
  });
  it("reads a value that is only a comment as empty", () => {
    expect(kv("A= # why\nB=#kept")).toEqual({ A: "", B: "#kept" });
  });
  it("rejects text after a closing quote, but allows a comment", () => {
    const r = parseDotenv('A="x"y\nB="x" # why');
    expect(r.errors.map((e) => e.line)).toEqual([1]);
    expect(r.entries.map((e) => [e.key, e.value])).toEqual([["B", "x"]]);
  });
  it("keeps equals signs inside values and allows empty values", () => {
    expect(kv("URL=postgres://u:p@h/db?x=1\nEMPTY=")).toEqual({ URL: "postgres://u:p@h/db?x=1", EMPTY: "" });
  });
  it("reports bad lines with line numbers", () => {
    const r = parseDotenv("OK=1\nnot a pair\n1BAD=x\nQ=\"open");
    expect(r.entries.map((e) => e.key)).toEqual(["OK"]);
    expect(r.errors.map((e) => e.line)).toEqual([2, 3, 4]);
  });
  it("lets the last duplicate win and flags it", () => {
    const r = parseDotenv("A=1\nA=2");
    expect(r.entries).toEqual([{ key: "A", value: "2", line: 2, overrides: true }]);
  });
  it("does not expand variables", () => {
    expect(kv("A=$HOME\nB=${A}x")).toEqual({ A: "$HOME", B: "${A}x" });
  });
});

describe("helpers", () => {
  it("detects public prefixes", () => {
    expect(isPublicKey("NEXT_PUBLIC_API")).toBe(true);
    expect(isPublicKey("VITE_KEY")).toBe(true);
    expect(isPublicKey("DATABASE_URL")).toBe(false);
  });
  it("masks values without leaking length beyond 12", () => {
    expect(maskValue("")).toBe("(empty)");
    expect(maskValue("x".repeat(40))).toHaveLength(12);
  });
});
