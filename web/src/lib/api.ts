export class ApiError extends Error {
  status: number;
  fields: Record<string, string>;
  constructor(status: number, message: string, fields: Record<string, string> = {}) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.fields = fields;
  }
}

let onUnauthorized: () => void = () => {};
/** Called once for every 401. The app uses it to re-read /state, which then shows the login screen. */
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

const FALLBACK: Record<number, string> = {
  400: "The request was not understood.",
  401: "You are signed out.",
  403: "That is not allowed.",
  404: "Not found.",
  409: "That conflicts with the current state.",
  422: "Some values are not valid.",
  429: "Too many attempts. Wait a minute and try again.",
};

async function toError(res: Response): Promise<ApiError> {
  let message = "";
  let fields: Record<string, string> = {};
  try {
    const body = (await res.json()) as { error?: string; fields?: Record<string, string> };
    message = body.error ?? "";
    fields = body.fields ?? {};
  } catch {
    // body is empty or not JSON
  }
  return new ApiError(res.status, message || FALLBACK[res.status] || `Request failed (${res.status}).`, fields);
}

/** A dead connection must not keep a page on old data or hold one of the browser's few connections. */
export const GET_TIMEOUT_MS = 20_000;
export const CHANGE_TIMEOUT_MS = 60_000;

export async function request<T = void>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  let res: Response;
  const timeout = AbortSignal.timeout(method === "GET" ? GET_TIMEOUT_MS : CHANGE_TIMEOUT_MS);
  try {
    res = await fetch(`/api${path}`, {
      method,
      credentials: "same-origin",
      headers: body === undefined ? { Accept: "application/json" } : { Accept: "application/json", "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
      signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
    });
  } catch (e) {
    if (signal?.aborted) throw e;
    if (timeout.aborted) throw new ApiError(0, "Shiplet took too long to answer. Check your connection and try again.");
    throw new ApiError(0, "Cannot reach Shiplet. Check your connection.");
  }
  if (!res.ok) {
    if (res.status === 401) onUnauthorized();
    throw await toError(res);
  }
  if (res.status === 204 || res.status === 202) return undefined as T;
  const type = res.headers.get("content-type") ?? "";
  if (type.includes("application/json")) return (await res.json()) as T;
  return (await res.text()) as T;
}

export const api = {
  get: <T>(path: string, signal?: AbortSignal) => request<T>("GET", path, undefined, signal),
  post: <T = void>(path: string, body?: unknown) => request<T>("POST", path, body ?? {}),
  put: <T = void>(path: string, body: unknown) => request<T>("PUT", path, body),
  patch: <T>(path: string, body: unknown) => request<T>("PATCH", path, body),
  del: <T = void>(path: string, body?: unknown) => request<T>("DELETE", path, body),
};

export const errorMessage = (e: unknown) => (e instanceof Error ? e.message : "Something went wrong.");
