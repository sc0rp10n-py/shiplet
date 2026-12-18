import { cleanService } from "@/lib/labels";
import type { Service, ServiceInput } from "@/lib/types";

/**
 * How a service of a fresh scan relates to the project's services:
 * - new: the scan found it, the project does not have it
 * - changed: both have it, with different settings
 * - same: both have it, nothing differs
 * - missing: the project has it, the scan did not find it
 */
export type SyncKind = "new" | "changed" | "same" | "missing";

export interface SyncRow {
  name: string;
  kind: SyncKind;
  /** The scan's version. Not set for "missing". */
  found?: ServiceInput;
  /** The project's version. Not set for "new". */
  existing?: Service;
  /** Names of the settings that differ. Only set for "changed". */
  changes: string[];
}

/** What the user ticked for each row, by service name. A row with no entry gets its default. */
export type SyncChoices = Record<string, boolean>;

export function toInput(s: Service): ServiceInput {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  const { id, projectId, ...rest } = s;
  return rest;
}

/** The settings of a service as the server would store them, so "." and an empty root count as equal. */
function normalize(s: ServiceInput): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(cleanService(s))) {
    if (v === 0) continue;
    out[k] = v;
  }
  out.root ??= ".";
  out.context ??= ".";
  if (out.healthPath === "/") delete out.healthPath;
  return out;
}

/** Names of the settings that differ between two versions of a service. */
export function changedSettings(a: ServiceInput, b: ServiceInput): string[] {
  const x = normalize(a);
  const y = normalize(b);
  const keys = new Set([...Object.keys(x), ...Object.keys(y)]);
  return [...keys].filter((k) => JSON.stringify(x[k]) !== JSON.stringify(y[k])).sort();
}

/** Services of the scan first, in scan order, then the project's services the scan did not find. */
export function compareServices(existing: Service[], found: ServiceInput[]): SyncRow[] {
  const byName = new Map(existing.map((s) => [s.name, s]));
  const seen = new Set<string>();
  const rows: SyncRow[] = [];
  for (const f of found) {
    seen.add(f.name);
    const e = byName.get(f.name);
    if (!e) {
      rows.push({ name: f.name, kind: "new", found: f, changes: [] });
      continue;
    }
    const changes = changedSettings(toInput(e), f);
    rows.push({ name: f.name, kind: changes.length ? "changed" : "same", found: f, existing: e, changes });
  }
  for (const e of existing) {
    if (!seen.has(e.name)) rows.push({ name: e.name, kind: "missing", existing: e, changes: [] });
  }
  return rows;
}

/**
 * Whether a row is ticked. New services default to on. Updating and removing
 * default to off, because the project's own settings may have been set by hand.
 * The exception is removal under a Compose file: a service that is not in the
 * file makes every deploy fail, so it has to go.
 */
export function isChosen(row: SyncRow, choices: SyncChoices, fromCompose: boolean): boolean {
  const set = choices[row.name];
  if (set !== undefined) return set;
  return row.kind === "new" || (row.kind === "missing" && fromCompose);
}

export type SyncStep =
  | { op: "add"; input: ServiceInput }
  | { op: "update"; id: number; input: ServiceInput }
  | { op: "remove"; id: number; name: string };

/** The calls that apply the choices. Adds come first so the project is never left without a service. */
export function planSteps(rows: SyncRow[], choices: SyncChoices, fromCompose: boolean): SyncStep[] {
  const on = rows.filter((r) => isChosen(r, choices, fromCompose));
  return [
    ...on.filter((r) => r.kind === "new").map((r): SyncStep => ({ op: "add", input: r.found! })),
    ...on.filter((r) => r.kind === "changed").map((r): SyncStep => ({ op: "update", id: r.existing!.id, input: r.found! })),
    ...on.filter((r) => r.kind === "missing").map((r): SyncStep => ({ op: "remove", id: r.existing!.id, name: r.name })),
  ];
}

/**
 * Services that would still be in the project after the steps but are not in
 * the Compose file. The next deploy would fail on each of them.
 */
export function notInCompose(rows: SyncRow[], choices: SyncChoices): string[] {
  return rows.filter((r) => r.kind === "missing" && !isChosen(r, choices, true)).map((r) => r.name);
}

/** True when the steps would delete every service, which the server refuses. */
export function removesAll(rows: SyncRow[], choices: SyncChoices, fromCompose: boolean): boolean {
  const kept = rows.filter((r) => (r.kind === "missing" ? !isChosen(r, choices, fromCompose) : r.kind === "new" ? isChosen(r, choices, fromCompose) : true));
  return kept.length === 0;
}
