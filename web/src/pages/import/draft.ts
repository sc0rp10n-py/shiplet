import { isValidSlug } from "@/lib/addresses";
import { isPublicKey } from "@/lib/dotenv";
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
export type VarEnv = "prod" | "dev";
export interface StagedVar {
  /** Service name, or "" for shared. */
  service: string;
  env: VarEnv;
  key: string;
  value: string;
  buildTime: boolean;
  /** A value the scan of a repository file sealed. It has no `value`: the browser never sees it. */
  sealed?: string;
  /** The repository file it came from. */
  source?: string;
  /** The file gives the key no value. Only set for values sealed by a scan. */
  empty?: boolean;
}
/** What to do with a .env file of the repository. */
export type EnvChoice = VarEnv | "skip";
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
  /** What the user chose for each .env file, by path. A file not in here gets its default. */
  envChoices: Record<string, EnvChoice>;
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

export type EnvFile = ScanResult["envFiles"][number];

/** The service a .env file belongs to: "" is shared by all services. `found` is false for a folder no service lives in. */
export function envFileTarget(file: Pick<EnvFile, "dir">, services: { name: string; root: string }[]): { service: string; found: boolean } {
  if (file.dir === ".") return { service: "", found: true };
  let best: { name: string; root: string } | undefined;
  for (const s of services) {
    const inside = s.root !== "." && (file.dir === s.root || file.dir.startsWith(`${s.root}/`));
    if (inside && (!best || s.root.length > best.root.length)) best = s;
  }
  return best ? { service: best.name, found: true } : { service: "", found: false };
}

/**
 * The environment a file is imported into unless the user says otherwise. The names decide:
 * .env and .env.local are production, .env.development and .env.dev are dev.
 * Test and example files are skipped, and so are files in a folder no service lives in.
 */
export function defaultEnvChoice(file: Pick<EnvFile, "kind" | "dir">, services: { name: string; root: string }[]): EnvChoice {
  if (!envFileTarget(file, services).found) return "skip";
  return file.kind === "prod" ? "prod" : file.kind === "dev" ? "dev" : "skip";
}

/**
 * The values of the chosen files. Files come in load order, so a later file replaces an earlier one
 * for the same environment, service and key.
 */
export function varsFromEnvFiles(files: EnvFile[], choices: Record<string, EnvChoice>, services: { name: string; root: string }[]): StagedVar[] {
  const out = new Map<string, StagedVar>();
  for (const f of files) {
    const choice = choices[f.path] ?? defaultEnvChoice(f, services);
    if (choice === "skip") continue;
    const { service } = envFileTarget(f, services);
    for (const v of f.vars) {
      out.set(`${choice}\u0000${service}\u0000${v.key}`, {
        service, env: choice, key: v.key, value: "", sealed: v.sealed, source: f.path, buildTime: isPublicKey(v.key),
        ...(v.empty ? { empty: true } : {}),
      });
    }
  }
  return [...out.values()];
}

/** Values that would be saved with nothing in them: a blank line in a file, or a pasted `KEY=`. */
export function emptyVars(vars: StagedVar[]): StagedVar[] {
  return vars.filter((v) => (v.sealed ? v.empty === true : v.value.trim() === ""));
}
