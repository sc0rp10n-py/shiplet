import type { EnvName, ServiceInput } from "./types";

export interface Address {
  service: string;
  host: string;
}

/**
 * Default hosts: the main web service gets the project host, other web
 * services get `<slug>-<service>`. Dev adds `-dev`. One level deep so one
 * wildcard certificate covers everything.
 */
export function hostFor(slug: string, service: string, isMain: boolean, env: EnvName, baseDomain: string): string {
  const label = isMain ? slug : `${slug}-${service}`;
  return `${env === "dev" ? `${label}-dev` : label}.${baseDomain}`;
}

const FRONT_NAMES = ["web", "frontend", "front", "client", "ui", "site", "www"];

/**
 * Which web service gets the bare project host by default: the first web
 * service that is Next.js or React, or is named like a frontend (first match
 * in list order); otherwise the first web service. Empty when there is none.
 */
export function defaultMainService(services: Pick<ServiceInput, "name" | "type" | "framework">[]): string {
  const webs = services.filter((s) => s.type === "web");
  const front = webs.find(
    (s) => s.framework === "nextjs" || s.framework === "react" || FRONT_NAMES.includes(s.name.toLowerCase()),
  );
  return (front ?? webs[0])?.name ?? "";
}

export function previewAddresses(
  slug: string,
  services: Pick<ServiceInput, "name" | "type" | "framework">[],
  mainService: string,
  env: EnvName,
  baseDomain: string,
): Address[] {
  const webs = services.filter((s) => s.type === "web");
  const main = webs.find((s) => s.name === mainService)?.name ?? defaultMainService(services);
  return webs.map((s) => ({ service: s.name, host: hostFor(slug || "name", s.name, s.name === main, env, baseDomain) }));
}

const SLUG = /^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$/;
export const isValidSlug = (s: string) => SLUG.test(s);
export const slugify = (s: string) =>
  s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 40);
