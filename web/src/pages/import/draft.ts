import { isValidSlug } from "@/lib/addresses";
import type { BuildMode, Repo, ScanResult, ServiceInput } from "@/lib/types";

export interface DraftService {
  key: string;
  input: ServiceInput;
  /** Things the scan wants the user to know about this proposal. */
  notes: string[];
}
export interface ComposeDraft {
  path: string;
  problems: string[];
  services: DraftService[];
}
export interface ScanDraft {
  commitSha: string;
  services: DraftService[];
  composeFiles: ComposeDraft[];
}
export interface StagedVar {
  /** Service name, or "" for shared. */
  service: string;
  key: string;
  value: string;
  buildTime: boolean;
}
export interface Draft {
  repo: Repo | null;
  /** "" means the services Shiplet found, otherwise the path of a Compose file. null means not chosen yet: follow shiplet.json, else the services found. */
  source: string | null;
  vars: StagedVar[];
  /** null means "derive from the repository". */
  slug: string | null;
  branch: string | null;
  buildMode: BuildMode;
  /** null means "use the default"; the default is always sent explicitly. */
  main: string | null;
  deploy: boolean;
}

let counter = 0;
export const newKey = () => `s${++counter}`;

export function draftFromScan(r: ScanResult): ScanDraft {
  const conv = (p: ScanResult["services"][number]): DraftService => ({ key: newKey(), input: { ...p.service }, notes: p.notes });
  return {
    commitSha: r.commitSha,
    services: r.services.map(conv),
    composeFiles: r.composeFiles.map((c) => ({ path: c.path, problems: c.problems, services: c.services.map(conv) })),
  };
}

export type ServiceErrors = Record<string, Record<string, string>>;

const NAME = /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/;
export function validateServices(items: DraftService[]): ServiceErrors {
  const out: ServiceErrors = {};
  const seen = new Map<string, number>();
  for (const it of items) seen.set(it.input.name, (seen.get(it.input.name) ?? 0) + 1);
  for (const it of items) {
    const e: Record<string, string> = {};
    const { name, port } = it.input;
    if (!name) e.name = "Give the service a name";
    else if (!NAME.test(name)) e.name = "Use lowercase letters, numbers and dashes";
    else if ((seen.get(name) ?? 0) > 1) e.name = "Another service has this name";
    // 0 means "no port", which only a web service must not have.
    if (port && (!Number.isInteger(port) || port < 1 || port > 65535)) e.port = "Use a port from 1 to 65535";
    else if (!port && it.input.type === "web") e.port = "A web service needs a port";
    if (Object.keys(e).length) out[it.key] = e;
  }
  return out;
}

export function slugError(slug: string): string {
  if (!slug) return "Give the project a name";
  if (!isValidSlug(slug)) return "Use lowercase letters, numbers and dashes, and start and end with a letter or number";
  return "";
}
