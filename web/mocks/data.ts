import { defaultMainService, hostFor } from "../src/lib/addresses.ts";
import type {
  Deployment, DeployStatus, EnvName, EnvVar, JobRun, Project, Repo, Role, Route, ScanResult, ServerInfo, Service, State, User,
} from "../src/lib/types";
import { bigBuildLines, buildLines, failedBuildLines, fetchLines, releaseLines, rolloutLines, type Stage } from "./logs.ts";

export const BASE_DOMAIN = "apps.example.com";
export const now = () => Date.now();
export const ago = (minutes: number) => new Date(now() - minutes * 60_000).toISOString();

export interface DeployRecord {
  dep: Deployment;
  slug: string;
  env: EnvName;
  lines: string[];
  /** offsets[i] = bytes after line i. */
  offsets: number[];
  images: { service: string; image: string; reused: boolean }[];
  compose: string;
  listeners: Set<(ev: "log" | "done") => void>;
  timers: ReturnType<typeof setTimeout>[];
}

/** A person in the mock. The password is never sent; hasPassword and the token only drive status and the invite page. */
export interface MockUser {
  user: Omit<User, "status" | "inviteExpiresAt">;
  disabled: boolean;
  hasPassword: boolean;
  /** Invite token, empty when there is no open invite. */
  token: string;
  inviteExpires: number;
}

/** The mock sign-in password for every person who has one. */
export const MOCK_PASSWORD = "demo-password-1";

export type Scenario = "normal" | "offline" | "caddy-down" | "empty" | "locked" | "create_app" | "install_app" | "login";

export interface Store {
  scenario: Scenario;
  phase: State["phase"];
  workerOnline: boolean;
  caddyRunning: boolean;
  syncing: boolean;
  projects: Project[];
  repos: Repo[];
  deployments: Map<number, DeployRecord>;
  vars: Map<string, EnvVar[]>;
  pending: Set<string>;
  runs: Map<number, JobRun[]>;
  jobLogs: Map<number, string>;
  nextId: { dep: number; svc: number; route: number; var: number; run: number; env: number; user: number };
  users: MockUser[];
  /** Who is signed in. */
  meId: number;
  scanPolls: Map<number, number>;
}

const SHAS = ["a91f3c2", "7be04d1", "c3d8e55", "02f6a9b", "e41b7c8", "5d9a2f0", "b7c61e3", "18e0d4a", "f20c9b6", "3a7d5e1", "9c14b8f", "d6e2a07"];
const sha = (i: number) => (SHAS[i % SHAS.length] + "0123456789abcdef0123456789abcdef01234567").slice(0, 40);
const MSGS = [
  "Fix cart total rounding for discounts", "Add order export to CSV", "Bump next to 15.3", "Handle empty cart on checkout",
  "Cache product listing for 60 seconds", "Rename env var PAYMENTS_KEY", "Add retry to the email worker", "Update footer links",
  "Fix flaky health check", "Add nightly report job", "Move images to a CDN path", "Remove unused dependencies",
  "Show stock level on product page", "Fix 500 on login with long email", "Add dark mode to the account page",
];
const AUTHORS = ["Maya Chen", "Tomas Reyes", "Priya Nair", "Sam Okafor"];

let envId = 0;
let depId = 100;
let svcId = 0;
let routeId = 0;

const OWNER_ID = 1;
const ADMIN_ID = 2;
const DEVELOPER_ID = 3;

/** Who the mock signs in as for each role switch (MOCK_ROLE). */
export const ROLE_USER: Record<Role, number> = { owner: OWNER_ID, admin: ADMIN_ID, developer: DEVELOPER_ID };

function seedUsers(): MockUser[] {
  const u = (id: number, username: string, role: Role, o: { all?: boolean; projects?: number[]; kind?: "github" | "password"; disabled?: boolean; invited?: boolean; login?: number | null }): MockUser => ({
    user: {
      id, username, role, allProjects: role !== "developer" || (o.all ?? false), projectIds: o.projects ?? [], kind: o.kind ?? "password",
      createdAt: ago(60 * 24 * (90 - id * 10)), lastLoginAt: o.login === null || o.invited ? null : ago(o.login ?? 120),
    },
    disabled: o.disabled ?? false,
    hasPassword: !o.invited,
    token: o.invited ? `mock-invite-${username}` : "",
    inviteExpires: o.invited ? now() + 5 * 24 * 3600_000 : 0,
  });
  return [
    u(OWNER_ID, "maya-chen", "owner", { kind: "github", login: 5 }),
    u(ADMIN_ID, "sam-okafor", "admin", { login: 60 * 7 }),
    u(DEVELOPER_ID, "priya-nair", "developer", { projects: [1], login: 60 * 26 }),
    u(4, "tomas-reyes", "developer", { projects: [2], invited: true }),
    u(5, "jordan-lee", "developer", { all: true, disabled: true, login: 60 * 24 * 12 }),
  ];
}

export function makeStore(scenario: Scenario, role: Role = "owner"): Store {
  envId = 0; depId = 100; svcId = 0; routeId = 0;
  const store: Store = {
    scenario,
    phase: "ready",
    workerOnline: scenario !== "offline",
    caddyRunning: scenario !== "caddy-down",
    syncing: false,
    projects: [],
    repos: [],
    deployments: new Map(),
    vars: new Map(),
    pending: new Set(),
    runs: new Map(),
    jobLogs: new Map(),
    nextId: { dep: 0, svc: 0, route: 0, var: 0, run: 0, env: 0, user: 6 },
    users: seedUsers(),
    meId: ROLE_USER[role],
    scanPolls: new Map(),
  };
  if (scenario === "locked" || scenario === "create_app" || scenario === "install_app" || scenario === "login") store.phase = scenario;
  store.repos = seedRepos();
  if (scenario !== "empty") seedProjects(store);
  store.nextId = { dep: depId + 1, svc: svcId + 1, route: routeId + 1, var: 1000, run: 5000, env: envId + 1, user: 6 };
  return store;
}

function svc(projectId: number, s: Omit<Service, "id" | "projectId" | "root" | "context"> & { root?: string }): Service {
  return { root: ".", context: ".", ...s, id: ++svcId, projectId };
}

function seedRepos(): Repo[] {
  const r = (id: number, fullName: string, o: Partial<Repo> & { minutes: number }): Repo => ({
    id, fullName, private: o.private ?? false, archived: o.archived ?? false, defaultBranch: o.defaultBranch ?? "main",
    pushedAt: ago(o.minutes), projects: o.projects ?? [],
  });
  return [
    r(1, "acme/new-experiment", { minutes: 12, private: true }),
    r(2, "acme/storefront", { minutes: 35, private: true, projects: ["storefront"] }),
    r(3, "acme/ledger-api", { minutes: 3, private: true, projects: ["ledger-api"] }),
    r(4, "acme/marketing-site", { minutes: 60 * 20 }),
    r(5, "acme/docs", { minutes: 60 * 26, projects: ["docs-site"] }),
    r(6, "acme/status-page", { minutes: 60 * 50, projects: ["status-page"] }),
    r(7, "acme/legacy-monolith", { minutes: 60 * 24 * 40, private: true, defaultBranch: "master" }),
    r(8, "acme/old-prototype", { minutes: 60 * 24 * 300, archived: true }),
    r(9, "acme/blog", { minutes: 60 * 24 * 5, projects: ["blog"] }),
    r(10, "acme/mobile-api", { minutes: 60 * 24 * 12, private: true }),
    r(11, "acme/design-tokens", { minutes: 60 * 24 * 80 }),
    r(12, "acme/data-pipeline", { minutes: 60 * 24 * 95, private: true }),
  ];
}

interface Seed {
  slug: string;
  repo: string;
  mode: "server" | "actions";
  compose?: string;
  services: (projectId: number) => Service[];
}

function seedProjects(st: Store) {
  const seeds: Seed[] = [
    {
      slug: "storefront", repo: "acme/storefront", mode: "server",
      services: (p) => [
        svc(p, { name: "web", type: "web", framework: "nextjs", port: 3000, releaseCommand: "npx prisma migrate deploy", healthPath: "/", memoryMb: 768 }),
        svc(p, { name: "api", type: "web", framework: "fastapi", root: "services/api", port: 8000, healthPath: "/health", watchPaths: ["services/api"] }),
        svc(p, { name: "worker", type: "worker", framework: "python", root: "services/worker", startCommand: "python -m worker" }),
        svc(p, { name: "nightly-report", type: "job", framework: "python", root: "services/reports", schedule: "0 3 * * *", startCommand: "python report.py" }),
        svc(p, { name: "db", type: "data", framework: "image", port: 5432 }),
      ],
    },
    { slug: "ledger-api", repo: "acme/ledger-api", mode: "server", services: (p) => [svc(p, { name: "api", type: "web", framework: "fastify", port: 3000, healthPath: "/healthz", releaseCommand: "node dist/migrate.js" })] },
    { slug: "docs-site", repo: "acme/docs", mode: "server", services: (p) => [svc(p, { name: "site", type: "web", framework: "react", port: 80 })] },
    { slug: "status-page", repo: "acme/status-page", mode: "actions", services: (p) => [svc(p, { name: "web", type: "web", framework: "node", port: 8080 })] },
    { slug: "blog", repo: "acme/blog", mode: "actions", services: (p) => [svc(p, { name: "web", type: "web", framework: "dockerfile", port: 4000 })] },
  ];

  seeds.forEach((sd, i) => {
    const id = i + 1;
    const services = sd.services(id);
    const project: Project = {
      id, slug: sd.slug, repoFullName: sd.repo, defaultBranch: "main", buildMode: sd.mode, createdAt: ago(60 * 24 * (200 - i * 30)),
      services, envs: [],
    };
    st.projects.push(project);
    for (const name of ["prod", "dev"] as const) {
      project.envs.push({
        id: ++envId, name, branch: name === "prod" ? "main" : "dev", enabled: false, authUser: "", liveDeploymentId: 0, routes: [], pendingChanges: false,
      });
    }
  });

  const dep = (slug: string, env: EnvName, status: DeployStatus, minutes: number, o: Partial<Deployment> & { stages?: Stage[]; lines?: string[] } = {}) => addDeployment(st, slug, env, status, minutes, o);

  // storefront: many deploys, so history paginates. Prod live, dev failed after a live one.
  for (let i = 23; i >= 0; i--) {
    if (i === 4) dep("storefront", "prod", "failed", 30 + 4 * 400 + 200, { error: "Build failed for web: process exited with code 1", lines: ["==> Building web", ...failedBuildLines("web")] });
    dep("storefront", "prod", i === 0 ? "live" : "replaced", 30 + i * 400, { canRollback: i < 5 && i > 0, trigger: i === 3 ? "manual" : "push", ...(i === 3 ? { triggeredBy: "sam-okafor" } : {}) });
  }
  dep("storefront", "dev", "replaced", 600, {});
  dep("storefront", "dev", "live", 300, {});
  dep("storefront", "dev", "failed", 18, { error: "Build failed for web: process exited with code 1", lines: [...fetchLines("acme/storefront", sha(2), MSGS[2]!), ...failedBuildLines("web")] });
  st.pending.add("storefront/prod");

  // ledger-api: one deploy running right now (started by startRunning), the previous one live; one with a huge failed log.
  dep("ledger-api", "prod", "replaced", 60 * 30, { canRollback: true });
  dep("ledger-api", "prod", "failed", 60 * 12, { error: "The server ran out of memory during the build (exit code 137).", lines: [...fetchLines("acme/ledger-api", sha(5), MSGS[5]!), ...bigBuildLines(12_400)] });
  dep("ledger-api", "prod", "live", 60 * 9, { canRollback: false });

  dep("docs-site", "prod", "replaced", 60 * 80, { canRollback: true });
  dep("docs-site", "prod", "live", 60 * 26);

  dep("status-page", "prod", "failed", 60 * 50, { trigger: "actions", error: "The image from GitHub Actions could not be pulled: unauthorized.", lines: ["==> Waiting for the workflow", "Workflow run 4821 finished", "Pulling ghcr.io/acme/status-page:3a7d5e1", `\x1b[31mError: unauthorized\x1b[0m`] });
  dep("blog", "prod", "live", 60 * 24 * 5, { trigger: "actions" });

  // Environments, routes, extra rows.
  for (const p of st.projects) enableEnv(st, p.slug, "prod");
  enableEnv(st, "storefront", "dev");

  // A custom domain and a job's runs.
  const sf = st.projects[0]!;
  const prod = sf.envs.find((e) => e.name === "prod")!;
  prod.routes.push({ id: ++routeId, environmentId: prod.id, serviceId: sf.services[0]!.id, host: "shop.acmeshop.com", path: "", custom: true });
  st.runs.set(sf.services[3]!.id, Array.from({ length: 8 }, (_, i) => ({
    id: 900 + i, trigger: i === 2 ? "manual" : "schedule", exitCode: i === 1 ? 1 : i === 0 ? null : 0,
    startedAt: ago(i === 0 ? 1 : 60 * 24 * i), finishedAt: i === 0 ? null : ago(60 * 24 * i - 2),
  } satisfies JobRun)));
  for (let i = 0; i < 8; i++) {
    st.jobLogs.set(900 + i, i === 1
      ? "Loading orders for 2026-05-0" + i + "\n\x1b[31mTraceback (most recent call last):\x1b[0m\n  File \"report.py\", line 41, in <module>\n    totals = load(day)\nValueError: no orders table in this database\n"
      : "Loading orders\nBuilding report for 2026-05-0" + i + "\nWrote 1 file, 18.2 kB\n\x1b[32mDone\x1b[0m\n");
  }

  // Env var names (never values).
  const mk = (slug: string, env: EnvName, list: [number, string, boolean, boolean][]) =>
    st.vars.set(`${slug}/${env}`, list.map(([serviceId, key, buildTime, pub], i) => ({ id: 100 + st.vars.size * 20 + i, serviceId, key, buildTime, public: pub, empty: slug === "storefront" && env === "prod" && key === "STRIPE_SECRET_KEY", updatedAt: ago(60 * 24 * (i + 1)) })));
  mk("storefront", "prod", [
    [0, "DATABASE_URL", false, false], [0, "SESSION_SECRET", false, false], [sf.services[0]!.id, "NEXT_PUBLIC_API_URL", true, true],
    [sf.services[0]!.id, "STRIPE_SECRET_KEY", false, false], [sf.services[1]!.id, "REDIS_URL", false, false],
  ]);
  mk("storefront", "dev", [[0, "DATABASE_URL", false, false]]);
}

function addDeployment(st: Store, slug: string, env: EnvName, status: DeployStatus, minutes: number, o: Partial<Deployment> & { stages?: Stage[]; lines?: string[] }): DeployRecord {
  const project = st.projects.find((p) => p.slug === slug)!;
  const e = project.envs.find((x) => x.name === env)!;
  const i = ++depId;
  const created = ago(minutes);
  const finished = status === "queued" ? null : ago(minutes - 2);
  const services = project.services.filter((s) => s.type !== "data").map((s) => s.name);
  const lines = o.lines ?? [
    ...fetchLines(project.repoFullName, sha(i), MSGS[i % MSGS.length]!),
    ...buildLines(services.slice(0, 2), 24),
    ...releaseLines(services[0] ?? "web", "npx prisma migrate deploy"),
    ...rolloutLines(services),
  ];
  const dep: Deployment = {
    id: i, environmentId: e.id, commitSha: sha(i), commitMessage: MSGS[i % MSGS.length]!, commitAuthor: AUTHORS[i % AUTHORS.length]!,
    trigger: o.trigger ?? "push", triggeredBy: o.triggeredBy ?? "", status, error: o.error ?? "", rollbackOf: o.rollbackOf ?? 0, createdAt: created,
    startedAt: status === "queued" ? null : ago(minutes - 0.2), finishedAt: finished, canRollback: o.canRollback ?? false,
  };
  const rec: DeployRecord = {
    dep, slug, env, lines, offsets: [], listeners: new Set(), timers: [],
    images: project.services.filter((s) => s.type !== "data").map((s, k) => ({ service: s.name, image: `shiplet-${slug}-${s.name}:${dep.commitSha.slice(0, 7)}`, reused: k > 0 && i % 2 === 0 })),
    compose: status === "failed" && lines.length < 30 ? "" : composeFor(project, env),
  };
  setOffsets(rec);
  st.deployments.set(i, rec);
  return rec;
}

export function setOffsets(rec: DeployRecord) {
  let total = 0;
  rec.offsets = rec.lines.map((l) => (total += Buffer.byteLength(l + "\n")));
}

export function composeFor(p: Project, env: EnvName): string {
  const lines = ["name: shiplet-" + p.slug + "-" + env, "services:"];
  p.services.forEach((s, i) => {
    lines.push(`  ${s.name}:`);
    lines.push(s.framework === "image" ? "    image: postgres:16" : `    image: shiplet-${p.slug}-${s.name}:latest`);
    if (s.port && s.type === "web") lines.push("    ports:", `      - "127.0.0.1:${20100 + i}:${s.port}"`);
    lines.push("    environment:", "      DATABASE_URL: <hidden>", "      NODE_ENV: production");
    lines.push("    mem_limit: " + (s.memoryMb ?? 512) + "m", "    pids_limit: 512", "    security_opt:", "      - no-new-privileges:true", "    restart: unless-stopped");
  });
  return lines.join("\n") + "\n";
}

/** Recomputes live, latest, routes for every environment from the deployment list. */
export function refreshEnvs(st: Store, p: Project) {
  for (const e of p.envs) {
    const list = [...st.deployments.values()].filter((r) => r.slug === p.slug && r.env === e.name).sort((a, b) => b.dep.id - a.dep.id);
    const live = list.find((r) => r.dep.status === "live");
    e.live = live?.dep;
    e.liveDeploymentId = live?.dep.id ?? 0;
    e.latest = list[0]?.dep;
    if (!e.live) delete e.live;
    if (!e.latest) delete e.latest;
    e.pendingChanges = st.pending.has(`${p.slug}/${e.name}`);
    if (e.enabled && live) {
      const custom = e.routes.filter((r) => r.custom);
      const webs = p.services.filter((s) => s.type === "web");
      const main = webs.find((s) => s.name === defaultMainService(webs));
      e.routes = [
        ...webs.map((s) => ({ id: e.routes.find((r) => !r.custom && r.serviceId === s.id)?.id ?? ++routeId, environmentId: e.id, serviceId: s.id, host: hostFor(p.slug, s.name, s === main, e.name, BASE_DOMAIN), path: "", custom: false } satisfies Route)),
        ...custom,
      ];
    }
  }
}

export function enableEnv(st: Store, slug: string, env: EnvName) {
  const p = st.projects.find((x) => x.slug === slug)!;
  const e = p.envs.find((x) => x.name === env)!;
  e.enabled = true;
  if (!e.authUser && env === "dev") e.authUser = "";
  refreshEnvs(st, p);
}

export function serverInfo(st: Store): ServerInfo {
  const GB = 1024 ** 3;
  const jitter = (n: number) => Math.round(n * (1 + Math.sin(now() / 7000) * 0.03));
  const services: NonNullable<ServerInfo["services"]> = [];
  for (const p of st.projects) {
    for (const e of p.envs) {
      if (!e.enabled || !e.live) continue;
      for (const s of p.services) {
        const stopped = p.slug === "ledger-api" && false;
        services.push({
          project: p.slug, env: e.name, service: s.name,
          state: stopped ? "exited" : p.slug === "storefront" && s.name === "worker" && e.name === "prod" ? "restarting" : "running",
          memory: jitter((s.type === "data" ? 310 : 120 + s.id * 37) * 1024 ** 2), cpuPercent: Math.round((0.4 + (s.id % 5) * 1.3) * 10) / 10,
        });
      }
    }
  }
  return {
    workerOnline: st.workerOnline, caddyRunning: st.caddyRunning,
    memoryTotal: 4 * GB, memoryUsed: jitter(2.6 * GB), diskTotal: 80 * GB, diskUsed: 61.5 * GB,
    imagesBytes: Math.round(9.8 * GB), buildCacheBytes: Math.round(4.3 * GB), lastCleanup: ago(60 * 30), services,
  };
}

type EnvFileKind = "prod" | "dev" | "test" | "example";

export function scanFor(repoId: number): ScanResult | { error: string } {
  const svc = (name: string, type: Service["type"], framework: Service["framework"], extra: Partial<Service> = {}) => ({ name, type, framework, root: ".", context: ".", ...extra });
  const envFile = (path: string, kind: EnvFileKind, keys: string[], sealed = true, empties: string[] = []) => {
    const i = path.lastIndexOf("/");
    return { path, dir: i < 0 ? "." : path.slice(0, i), name: path.slice(i + 1), kind, problems: [] as string[], vars: keys.map((key) => (sealed ? { key, sealed: "YWdlLWVuY3J5cHRpb24ub3JnL3YxCm1vY2s=", ...(empties.includes(key) ? { empty: true } : {}) } : { key })) };
  };
  switch (repoId) {
    case 7:
      return { error: "Could not read the repository: the branch master has no commits." };
    case 1:
      return {
        commitSha: sha(1),
        services: [
          { service: svc("web", "web", "nextjs", { root: "apps/web", context: ".", port: 3000, buildCommand: "pnpm --filter web build", startCommand: "pnpm --filter web start", watchPaths: ["apps/web", "packages/ui"] }), notes: ["Found a pnpm workspace, so the build uses the repository root.", "Next.js 15 detected from apps/web/package.json."] },
          { service: svc("api", "web", "fastapi", { root: "apps/api", port: 8000, startCommand: "uvicorn main:app --host 0.0.0.0 --port 8000", healthPath: "/health" }), notes: ["FastAPI detected from requirements.txt."] },
          { service: svc("sync", "worker", "python", { root: "scripts", startCommand: "python sync.py" }), notes: ["No web server found. Added as a worker, change it if this is a job."] },
        ],
        envFiles: [
          envFile(".env", "prod", ["DATABASE_URL", "SECRET_KEY"], true, ["DATABASE_URL"]),
          envFile(".env.local", "prod", ["SECRET_KEY"]),
          envFile(".env.development", "dev", ["DATABASE_URL", "DEBUG"]),
          envFile(".env.example", "example", ["DATABASE_URL", "SECRET_KEY", "DEBUG"], false),
          envFile("apps/web/.env.production", "prod", ["NEXT_PUBLIC_API_URL"]),
          envFile("apps/web/.env.test", "test", ["API_MOCK"]),
          { ...envFile("apps/api/.env", "prod", ["REDIS_URL"]), problems: ["line 3: unterminated quote"] },
        ],
        composeFiles: [
          { path: "docker-compose.yml", services: [{ service: svc("web", "web", "image", { port: 3000 }), notes: [] }, { service: svc("db", "data", "image", { port: 5432 }), notes: [] }], problems: [] },
          { path: "deploy/docker-compose.prod.yml", services: [], problems: ["Service db uses privileged mode, which is blocked.", "Service web mounts /var/run/docker.sock, which is blocked.", "Service web mounts ../secrets outside the repository."] },
        ],
      };
    case 4:
      return { commitSha: sha(4), services: [{ service: svc("site", "web", "react", { port: 80, buildCommand: "npm run build" }), notes: ["Vite project. The built files are served by a small web server."] }], composeFiles: [], envFiles: [] };
    default:
      return { commitSha: sha(repoId), services: [{ service: svc("app", "web", "dockerfile", { port: 3000 }), notes: ["Using the Dockerfile in the repository root."] }], composeFiles: [], envFiles: [] };
  }
}
