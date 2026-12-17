import { describe, expect, it } from "vitest";
import { LogBuffer } from "./logbuffer";

describe("LogBuffer", () => {
  it("joins chunks that split a line", () => {
    const b = new LogBuffer();
    b.append("hel");
    b.append("lo\nwor");
    expect(b.count).toBe(2);
    expect(b.line(0)).toBe("hello");
    expect(b.line(1)).toBe("wor");
    b.append("ld\n");
    expect(b.text()).toBe("hello\nworld");
  });
  it("ignores chunks it has already seen after a reconnect", () => {
    const b = new LogBuffer();
    expect(b.append("a\n", 2)).toBe(true);
    expect(b.append("b\n", 4)).toBe(true);
    expect(b.append("b\n", 4)).toBe(false);
    expect(b.append("a\n", 2)).toBe(false);
    expect(b.text()).toBe("a\nb");
    expect(b.offset).toBe(4);
  });
  it("keeps only the last version of a progress line", () => {
    const b = new LogBuffer();
    b.append("10%\r50%\r100%\ndone\n");
    expect(b.line(0)).toBe("100%");
    expect(b.line(1)).toBe("done");
  });
  it("drops the oldest lines past the limit", () => {
    const b = new LogBuffer(100);
    for (let i = 0; i < 250; i++) b.append(`line ${i}\n`);
    expect(b.count).toBe(100);
    expect(b.line(0)).toBe("line 150");
    expect(b.droppedLines).toBe(150);
  });
  it("handles 100k lines quickly", () => {
    const b = new LogBuffer(200_000);
    const chunk = Array.from({ length: 1000 }, (_, i) => `row ${i}`).join("\n") + "\n";
    const t = performance.now();
    for (let i = 0; i < 100; i++) b.append(chunk);
    expect(b.count).toBe(100_000);
    expect(performance.now() - t).toBeLessThan(1000);
  });
  it("notifies subscribers with a new snapshot", () => {
    const b = new LogBuffer();
    let calls = 0;
    const off = b.subscribe(() => calls++);
    const s1 = b.getSnapshot();
    b.append("x\n");
    expect(calls).toBe(1);
    expect(b.getSnapshot()).not.toBe(s1);
    off();
    b.append("y\n");
    expect(calls).toBe(1);
  });
});
