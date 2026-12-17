import type { Framework, ServiceType } from "./types";

export const typeLabel: Record<ServiceType, string> = {
  web: "Web (public)",
  worker: "Worker (always running)",
  job: "Job (runs on a schedule)",
  data: "Data (database or storage)",
};
export const typeShort: Record<ServiceType, string> = { web: "Web", worker: "Worker", job: "Job", data: "Data" };

export const frameworkLabel: Record<Framework, string> = {
  nextjs: "Next.js",
  react: "React (Vite)",
  flask: "Flask",
  fastapi: "FastAPI",
  fastify: "Fastify",
  node: "Node.js",
  python: "Python",
  dockerfile: "Own Dockerfile",
  image: "Ready-made image",
};

import type { ServiceInput } from "./types";

/** Drops empty strings and empty lists so the server sees only what was set. */
export function cleanService(s: ServiceInput): ServiceInput {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(s)) {
    if (v === "" || v === undefined || (Array.isArray(v) && v.filter((x) => String(x).trim()).length === 0)) continue;
    out[k] = Array.isArray(v) ? v.map((x) => String(x).trim()).filter(Boolean) : typeof v === "string" ? v.trim() : v;
  }
  return out as unknown as ServiceInput;
}
