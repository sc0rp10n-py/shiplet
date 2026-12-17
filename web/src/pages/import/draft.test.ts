import { describe, expect, it } from "vitest";
import { validateServices, type DraftService } from "./draft";
import type { ServiceInput } from "@/lib/types";

const svc = (input: Partial<ServiceInput>): DraftService => ({
  key: input.name ?? "k",
  input: { name: "s", type: "web", framework: "node", root: ".", context: ".", ...input },
  notes: [],
});

describe("validateServices", () => {
  it("accepts a worker without a port, as the scan sends it", () => {
    expect(validateServices([svc({ name: "jobs", type: "worker", port: 0 }), svc({ name: "bot", type: "worker" })])).toEqual({});
  });
  it("asks a web service for a port", () => {
    expect(validateServices([svc({ name: "site", port: 0 })])).toEqual({ site: { port: "A web service needs a port" } });
  });
  it("rejects ports out of range", () => {
    expect(validateServices([svc({ name: "site", port: 70000 })])).toEqual({ site: { port: "Use a port from 1 to 65535" } });
  });
});
