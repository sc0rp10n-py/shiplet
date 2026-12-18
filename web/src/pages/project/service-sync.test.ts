import { describe, expect, it } from "vitest";
import type { Service, ServiceInput } from "@/lib/types";
import { changedSettings, compareServices, isChosen, notInCompose, planSteps, removesAll } from "./service-sync";

let id = 0;
const stored = (s: Partial<Service> & { name: string }): Service => ({ id: ++id, projectId: 1, type: "web", framework: "node", root: ".", context: ".", healthPath: "/", port: 3000, watchPaths: [], memoryMb: 0, cpus: 0, ...s });
const found = (s: Partial<ServiceInput> & { name: string }): ServiceInput => ({ type: "web", framework: "node", root: ".", context: ".", port: 3000, ...s });

describe("compareServices", () => {
  it("treats the server's defaults as equal to nothing", () => {
    // The server stores root ".", health path "/" and empty lists; a scan may leave them out.
    const rows = compareServices([stored({ name: "web" })], [{ name: "web", type: "web", framework: "node", port: 3000 }]);
    expect(rows).toMatchObject([{ name: "web", kind: "same", changes: [] }]);
  });

  it("sorts services into new, changed, same and missing", () => {
    const rows = compareServices(
      [stored({ name: "web" }), stored({ name: "api", port: 8000 }), stored({ name: "old", type: "worker", port: 0 })],
      [found({ name: "web" }), found({ name: "api", port: 9000, startCommand: "run" }), found({ name: "db", type: "data", framework: "image", port: 5432 })],
    );
    expect(rows.map((r) => [r.name, r.kind])).toEqual([["web", "same"], ["api", "changed"], ["db", "new"], ["old", "missing"]]);
    expect(rows[1]!.changes).toEqual(["port", "startCommand"]);
  });

  it("names the settings that differ, empty ones aside", () => {
    expect(changedSettings(found({ name: "a", buildCommand: "" }), found({ name: "a" }))).toEqual([]);
    expect(changedSettings(found({ name: "a", watchPaths: ["x"] }), found({ name: "a", watchPaths: ["x", "y"] }))).toEqual(["watchPaths"]);
  });
});

describe("choices", () => {
  const rows = () => compareServices(
    [stored({ name: "web" }), stored({ name: "api", port: 8000 }), stored({ name: "old", type: "worker", port: 0 })],
    [found({ name: "web" }), found({ name: "api", port: 9000 }), found({ name: "db", type: "data", framework: "image", port: 5432 })],
  );

  it("adds what is new and leaves hand-made settings and removals alone by default", () => {
    const steps = planSteps(rows(), {}, false);
    expect(steps.map((s) => s.op)).toEqual(["add"]);
  });

  it("applies the ticks, adding first and removing last", () => {
    const steps = planSteps(rows(), { api: true, old: true, db: true }, false);
    expect(steps.map((s) => s.op)).toEqual(["add", "update", "remove"]);
  });

  it("can be told not to add", () => {
    expect(planSteps(rows(), { db: false }, false)).toEqual([]);
  });

  it("removes services the Compose file lacks unless told otherwise", () => {
    const r = rows();
    expect(isChosen(r.find((x) => x.name === "api")!, {}, true)).toBe(false); // changed: still off
    expect(planSteps(r, {}, true).map((s) => s.op)).toEqual(["add", "remove"]);
    expect(notInCompose(r, {})).toEqual([]);
    expect(notInCompose(r, { old: false })).toEqual(["old"]);
  });

  it("notices when every service would go", () => {
    const only = compareServices([stored({ name: "a" })], [found({ name: "b" })]);
    expect(removesAll(only, { b: false, a: true }, false)).toBe(true);
    expect(removesAll(only, { b: true, a: true }, false)).toBe(false);
    expect(removesAll(only, {}, false)).toBe(false);
  });
});
