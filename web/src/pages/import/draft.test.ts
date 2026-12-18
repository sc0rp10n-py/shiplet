import { describe, expect, it } from "vitest";
import { defaultEnvChoice, emptyVars, envFileTarget, validateServices, varsFromEnvFiles, type DraftService, type EnvFile, type StagedVar } from "./draft";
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

describe("env files", () => {
  const services = [{ name: "web", root: "apps/web" }, { name: "api", root: "apps/api" }, { name: "site", root: "." }];
  const file = (path: string, kind: EnvFile["kind"], keys: string[]): EnvFile => {
    const i = path.lastIndexOf("/");
    return { path, dir: i < 0 ? "." : path.slice(0, i), name: path.slice(i + 1), kind, problems: [], vars: keys.map((key) => ({ key, sealed: `sealed-${path}-${key}` })) };
  };

  it("puts root files with every service and folder files with the service in that folder", () => {
    expect(envFileTarget({ dir: "." }, services)).toEqual({ service: "", found: true });
    expect(envFileTarget({ dir: "apps/web" }, services)).toEqual({ service: "web", found: true });
    expect(envFileTarget({ dir: "apps/web/src" }, services)).toEqual({ service: "web", found: true });
    expect(envFileTarget({ dir: "apps/webby" }, services)).toEqual({ service: "", found: false });
    expect(envFileTarget({ dir: "tools" }, services)).toEqual({ service: "", found: false });
  });

  it("picks the deepest service root", () => {
    const nested = [{ name: "outer", root: "apps" }, { name: "inner", root: "apps/web" }];
    expect(envFileTarget({ dir: "apps/web" }, nested).service).toBe("inner");
    expect(envFileTarget({ dir: "apps/other" }, nested).service).toBe("outer");
  });

  it("chooses the environment from the file name", () => {
    expect(defaultEnvChoice({ kind: "prod", dir: "." }, services)).toBe("prod");
    expect(defaultEnvChoice({ kind: "dev", dir: "apps/api" }, services)).toBe("dev");
    expect(defaultEnvChoice({ kind: "test", dir: "." }, services)).toBe("skip");
    expect(defaultEnvChoice({ kind: "example", dir: "." }, services)).toBe("skip");
    expect(defaultEnvChoice({ kind: "prod", dir: "tools" }, services)).toBe("skip");
  });

  it("stages sealed values per environment and service, later files winning", () => {
    const files = [
      file(".env", "prod", ["A", "B"]),
      file(".env.production", "prod", ["B", "NEXT_PUBLIC_URL"]),
      file(".env.development", "dev", ["A"]),
      file(".env.test", "test", ["T"]),
      file("apps/web/.env", "prod", ["A"]),
    ];
    const vars = varsFromEnvFiles(files, {}, services);
    const id = (v: StagedVar) => `${v.env}/${v.service || "*"}/${v.key}`;
    expect(vars.map(id).sort()).toEqual(["dev/*/A", "prod/*/A", "prod/*/B", "prod/*/NEXT_PUBLIC_URL", "prod/web/A"]);
    const b = vars.find((v) => id(v) === "prod/*/B")!;
    expect(b.sealed).toBe("sealed-.env.production-B");
    expect(b.value).toBe("");
    expect(vars.find((v) => v.key === "NEXT_PUBLIC_URL")!.buildTime).toBe(true);
    expect(vars.find((v) => v.key === "A" && v.service === "web")!.source).toBe("apps/web/.env");
  });

  it("follows the user's choices", () => {
    const files = [file(".env", "prod", ["A"]), file(".env.test", "test", ["T"])];
    const vars = varsFromEnvFiles(files, { ".env": "dev", ".env.test": "prod" }, services);
    expect(vars.map((v) => `${v.env}/${v.key}`).sort()).toEqual(["dev/A", "prod/T"]);
    expect(varsFromEnvFiles(files, { ".env": "skip" }, services)).toEqual([]);
  });
});

describe("empty values", () => {
  const sealed = (key: string, empty?: boolean): StagedVar => ({ service: "", env: "prod", key, value: "", sealed: "x", buildTime: false, ...(empty ? { empty: true } : {}) });
  const pasted = (key: string, value: string): StagedVar => ({ service: "", env: "prod", key, value, buildTime: false });

  it("flags sealed values the file left blank and pasted values with nothing in them", () => {
    const found = emptyVars([sealed("DATABASE_URL", true), sealed("TOKEN"), pasted("A", ""), pasted("B", "  "), pasted("C", "x")]);
    expect(found.map((v) => v.key)).toEqual(["DATABASE_URL", "A", "B"]);
  });

  it("carries the flag from the scan and drops it when a later file gives a value", () => {
    const f = (path: string, vars: EnvFile["vars"]): EnvFile => ({ path, dir: ".", name: path, kind: "prod", problems: [], vars });
    const files = [f(".env", [{ key: "DATABASE_URL", sealed: "a", empty: true }, { key: "PORT", sealed: "b" }]), f(".env.local", [{ key: "DATABASE_URL", sealed: "c" }])];
    expect(emptyVars(varsFromEnvFiles(files.slice(0, 1), {}, [])).map((v) => v.key)).toEqual(["DATABASE_URL"]);
    expect(emptyVars(varsFromEnvFiles(files, {}, []))).toEqual([]);
  });
});
