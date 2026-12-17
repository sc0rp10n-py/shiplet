import type { EnvName } from "./types";

/** Search params for links: prod is the default and stays out of the URL. */
export const envToSearch = (env: EnvName): { env?: "dev" } => (env === "dev" ? { env: "dev" } : {});
export const envTitle = (env: EnvName) => (env === "prod" ? "Production" : "Dev");

import type { Environment, Route } from "./types";

/** The route to show as "the site": a root path route first, custom domains before default hosts. */
export function primaryRoute(env: Environment | undefined): Route | undefined {
  const roots = (env?.routes ?? []).filter((r) => r.path === "" || r.path === "/");
  return roots.find((r) => r.custom) ?? roots[0] ?? env?.routes[0];
}
export const routeUrl = (r: Route) => `https://${r.host}${r.path === "/" ? "" : r.path}`;
