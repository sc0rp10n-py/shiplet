import { afterEach, describe, expect, it, vi } from "vitest";
import { api, ApiError, CHANGE_TIMEOUT_MS, GET_TIMEOUT_MS, setUnauthorizedHandler } from "./api";

const reply = (status: number, body?: unknown, type = "application/json") =>
  vi.stubGlobal("fetch", vi.fn(async () => new Response(body === undefined ? null : typeof body === "string" ? body : JSON.stringify(body), { status, headers: { "content-type": type } })));

afterEach(() => vi.unstubAllGlobals());

describe("api wrapper", () => {
  it("returns parsed JSON and sends JSON bodies", async () => {
    reply(200, { ok: 1 });
    expect(await api.post<{ ok: number }>("/x", { a: 1 })).toEqual({ ok: 1 });
    const [url, init] = vi.mocked(fetch).mock.calls[0]!;
    expect(url).toBe("/api/x");
    expect(init?.method).toBe("POST");
    expect(init?.body).toBe('{"a":1}');
  });
  it("treats 202 and 204 as empty", async () => {
    reply(204);
    expect(await api.post("/x")).toBeUndefined();
  });
  it("returns plain text for text responses", async () => {
    reply(200, "line 1\n", "text/plain");
    expect(await api.get<string>("/job-runs/1/log")).toBe("line 1\n");
  });
  it("keeps the server message and field errors", async () => {
    reply(422, { error: "Some values are not valid.", fields: { slug: "already used" } });
    const e = await api.post("/projects", {}).catch((x: unknown) => x);
    expect(e).toBeInstanceOf(ApiError);
    expect(e).toMatchObject({ status: 422, message: "Some values are not valid.", fields: { slug: "already used" } });
  });
  it("falls back to a plain message when the body is not JSON", async () => {
    reply(409, "nope", "text/plain");
    await expect(api.post("/x")).rejects.toMatchObject({ status: 409, message: "That conflicts with the current state." });
  });
  it("calls the unauthorized handler on 401", async () => {
    const fn = vi.fn();
    setUnauthorizedHandler(fn);
    reply(401, { error: "sign in" });
    await expect(api.get("/projects")).rejects.toMatchObject({ status: 401 });
    expect(fn).toHaveBeenCalledOnce();
    setUnauthorizedHandler(() => {});
  });
  it("reports a network failure as status 0", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("failed"); }));
    await expect(api.get("/state")).rejects.toMatchObject({ status: 0 });
  });
  it("gives GET 20 s and changes 60 s, and explains a timeout", async () => {
    const asked: number[] = [];
    const timeoutSignal = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
      asked.push(ms);
      return timeoutSignal.signal;
    });
    // A request that never answers and only ends when it is aborted.
    vi.stubGlobal("fetch", vi.fn((_u: string, init?: RequestInit) => new Promise((_res, rej) => {
      init?.signal?.addEventListener("abort", () => rej(new DOMException("timed out", "TimeoutError")));
    })));
    const pending = api.get("/projects");
    timeoutSignal.abort();
    await expect(pending).rejects.toMatchObject({ status: 0, message: expect.stringContaining("took too long") });
    void api.post("/x").catch(() => {});
    expect(asked).toEqual([GET_TIMEOUT_MS, CHANGE_TIMEOUT_MS]);
    expect([GET_TIMEOUT_MS, CHANGE_TIMEOUT_MS]).toEqual([20_000, 60_000]);
    vi.restoreAllMocks();
  });
  it("lets a caller cancel a request without a timeout message", async () => {
    vi.stubGlobal("fetch", vi.fn((_u: string, init?: RequestInit) => new Promise((_res, rej) => {
      init?.signal?.addEventListener("abort", () => rej(new DOMException("aborted", "AbortError")));
    })));
    const ac = new AbortController();
    const pending = api.get("/projects", ac.signal);
    ac.abort();
    await expect(pending).rejects.toMatchObject({ name: "AbortError" });
  });
});
