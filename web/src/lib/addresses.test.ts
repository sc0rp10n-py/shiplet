import { describe, expect, it } from "vitest";
import { defaultMainService, hostFor, isValidSlug, previewAddresses, slugify } from "./addresses";

describe("addresses", () => {
  it("gives the main service the bare project host", () => {
    expect(hostFor("shop", "web", true, "prod", "example.com")).toBe("shop.example.com");
    expect(hostFor("shop", "api", false, "prod", "example.com")).toBe("shop-api.example.com");
    expect(hostFor("shop", "api", false, "dev", "example.com")).toBe("shop-api-dev.example.com");
  });
  it("defaults the main service to the first web service and ignores other types", () => {
    const out = previewAddresses("shop", [
      { name: "worker", type: "worker", framework: "python" }, { name: "api", type: "web", framework: "fastapi" }, { name: "docs", type: "web", framework: "node" },
    ], "", "prod", "x.dev");
    expect(out).toEqual([
      { service: "api", host: "shop.x.dev" },
      { service: "docs", host: "shop-docs.x.dev" },
    ]);
  });
  it("uses the chosen main service", () => {
    const out = previewAddresses("shop", [{ name: "api", type: "web", framework: "node" }, { name: "site", type: "web", framework: "node" }], "site", "prod", "x.dev");
    expect(out.map((a) => a.host)).toEqual(["shop-api.x.dev", "shop.x.dev"]);
  });
  it("picks the default main service", () => {
    const w = (name: string, framework: "nextjs" | "react" | "fastapi" | "node") => ({ name, type: "web" as const, framework });
    expect(defaultMainService([w("api", "fastapi"), w("app", "nextjs")])).toBe("app");
    expect(defaultMainService([w("api", "fastapi"), w("client", "node"), w("app", "react")])).toBe("client");
    expect(defaultMainService([w("api", "fastapi"), w("admin", "node")])).toBe("api");
    expect(defaultMainService([{ name: "w", type: "worker", framework: "python" }])).toBe("");
  });
  it("validates and builds slugs", () => {
    expect(slugify("My Repo_Name!")).toBe("my-repo-name");
    expect(isValidSlug("my-repo")).toBe(true);
    expect(isValidSlug("-bad")).toBe(false);
    expect(isValidSlug("Upper")).toBe(false);
  });
});
