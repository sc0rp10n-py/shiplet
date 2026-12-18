import type { IncomingMessage, ServerResponse } from "node:http";
import type { Plugin } from "vite";
import { defaultMainService } from "../src/lib/addresses.ts";
import type {
  Deployment, DeploymentDetail, EnvName, EnvVar, JobRun, Project, ProjectCreate, Role, Service, ServiceInput, State, User, UserInput,
} from "../src/lib/types";
import {
  BASE_DOMAIN, composeFor, enableEnv, makeStore, MOCK_PASSWORD, refreshEnvs, ROLE_USER, scanFor, serverInfo, setOffsets,
  type DeployRecord, type MockUser, type Scenario,
} from "./data.ts";
import { buildLines, failedBuildLines, fetchLines, releaseLines, rolloutLines, serviceLogLine } from "./logs.ts";

/**
 * A fake Shiplet API that follows docs/openapi.yaml, served by the Vite dev
 * server. It is only loaded by `pnpm dev:mock` and is never part of the build.
 * Open /__mock to switch scenarios (offline worker, setup screens, empty) and the signed-in role.
 * MOCK_ROLE=owner|admin|developer sets the role at start. The developer is limited to one project.
 */
export function mockApi(): Plugin {
  const fromEnv = process.env.MOCK_ROLE;
  let role: Role = fromEnv === "admin" || fromEnv === "developer" ? fromEnv : "owner";
  let st = makeStore("normal", role);
  const eventClients = new Set<ServerResponse>();
  let changeTimer: ReturnType<typeof setTimeout> | undefined;

  function emitChange() {
    if (changeTimer) return;
    changeTimer = setTimeout(() => {
      changeTimer = undefined;
      for (const c of eventClients) c.write("event: change\ndata:\n\n");
    }, 250);
  }

  function reset(s: Scenario) {
    for (const r of st.deployments.values()) r.timers.forEach(clearTimeout);
    st = makeStore(s, role);
    startSeededRun();
    emitChange();
  }

  // ---------------------------------------------------------------- helpers
  type Result = { status?: number; json?: unknown; text?: string; headers?: Record<string, string> };
  const json = (data: unknown, status = 200): Result => ({ status, json: data });
  const empty = (status = 204): Result => ({ status });
  const fail = (status: number, error: string, fields?: Record<string, string>): Result => json({ error, ...(fields ? { fields } : {}) }, status);
  const project = (slug: string) => st.projects.find((p) => p.slug === slug);
  const meRow = () => st.users.find((u) => u.user.id === st.meId) ?? st.users[0]!;
  const me = () => meRow().user;
  const isAdmin = () => me().role !== "developer";
  const canSee = (p: Project) => isAdmin() || me().allProjects || me().projectIds.includes(p.id ?? -1);
  const status = (m: MockUser): User["status"] => (m.disabled ? "disabled" : m.hasPassword ? "active" : "invited");
  const pub = (m: MockUser): User => ({
    ...m.user, status: status(m),
    ...(status(m) === "invited" ? { inviteExpiresAt: new Date(m.inviteExpires).toISOString() } : {}),
  });
  const userById = (id: string | undefined) => st.users.find((u) => u.user.id === Number(id));
  const newToken = () => `mock-${Math.random().toString(36).slice(2, 12)}${Math.random().toString(36).slice(2, 12)}`;
  const inviteFor = (m: MockUser, req: IncomingMessage) => {
    m.token = newToken();
    m.inviteExpires = Date.now() + 7 * 24 * 3600_000;
    m.hasPassword = false;
    return { user: pub(m), inviteUrl: `http://${req.headers.host ?? "localhost"}/invite#${m.token}`, expiresAt: new Date(m.inviteExpires).toISOString() };
  };
  const signIn = (m: MockUser) => {
    m.user.lastLoginAt = new Date().toISOString();
    st.meId = m.user.id;
    st.phase = "ready";
  };
  const detail = (r: DeployRecord): DeploymentDetail => ({ ...r.dep, projectSlug: r.slug, env: r.env, images: r.images, compose: r.compose });
  const finished = (s: Deployment["status"]) => ["live", "replaced", "failed", "superseded", "canceled"].includes(s);

  function pend(slug: string) {
    st.pending.add(`${slug}/prod`);
    if (project(slug)?.envs.find((e) => e.name === "dev")?.enabled) st.pending.add(`${slug}/dev`);
  }
  function view(p: Project): Project {
    refreshEnvs(st, p);
    p.repoId = st.repos.find((r) => r.fullName === p.repoFullName)?.id;
    return p;
  }

  // ---------------------------------------------------------------- deployments
  function appendLines(rec: DeployRecord, lines: string[]) {
    rec.lines.push(...lines);
    setOffsets(rec);
    rec.listeners.forEach((l) => l("log"));
  }

  function finish(rec: DeployRecord, status: Deployment["status"], error = "") {
    rec.dep.status = status;
    rec.dep.error = error;
    rec.dep.finishedAt = new Date().toISOString();
    if (status === "live") {
      for (const o of st.deployments.values()) {
        if (o !== rec && o.slug === rec.slug && o.env === rec.env && o.dep.status === "live") {
          o.dep.status = "replaced";
          o.dep.canRollback = true;
        }
      }
      st.pending.delete(`${rec.slug}/${rec.env}`);
    }
    const owner = project(rec.slug);
    if (owner) refreshEnvs(st, owner);
    rec.listeners.forEach((l) => l("done"));
    emitChange();
  }

  /** Walks a deployment through its steps, with log lines arriving gradually. */
  function simulate(rec: DeployRecord, opts: { fail?: boolean; rollback?: boolean; slow?: number } = {}) {
    const p = project(rec.slug)!;
    const names = p.services.filter((s) => s.type !== "data").map((s) => s.name);
    const k = opts.slow ?? 1;
    const stages: { status: Deployment["status"]; lines: string[]; ms: number }[] = [
      { status: "fetching", lines: fetchLines(p.repoFullName, rec.dep.commitSha, rec.dep.commitMessage), ms: 1500 * k },
      ...(opts.rollback ? [] : [{ status: "building" as const, lines: opts.fail ? failedBuildLines(names[0] ?? "web") : buildLines(names.slice(0, 2), 40), ms: 12_000 * k }]),
    ];
    if (!opts.fail) {
      const rel = p.services.find((s) => s.releaseCommand);
      if (rel) stages.push({ status: "releasing", lines: releaseLines(rel.name, rel.releaseCommand!), ms: 2500 * k });
      stages.push({ status: "rolling_out", lines: rolloutLines(names), ms: 3000 * k });
    }
    let at = 0;
    const later = (ms: number, fn: () => void) => rec.timers.push(setTimeout(fn, at + ms));
    // A worker that is offline never picks the deploy up.
    if (!st.workerOnline) return;
    rec.dep.startedAt = null;
    for (const s of stages) {
      later(0, () => {
        rec.dep.status = s.status;
        rec.dep.startedAt ??= new Date().toISOString();
        if (project(rec.slug)) refreshEnvs(st, p);
        emitChange();
      });
      const step = s.ms / Math.max(s.lines.length, 1);
      s.lines.forEach((line, i) => later(i * step, () => appendLines(rec, [line])));
      at += s.ms;
    }
    later(200, () => (opts.fail
      ? finish(rec, "failed", `Build failed for ${names[0] ?? "web"}: process exited with code 1`)
      : finish(rec, "live")));
  }

  function newDeployment(slug: string, env: EnvName, o: { rollbackTo?: number } = {}): DeployRecord {
    const p = project(slug)!;
    const e = p.envs.find((x) => x.name === env)!;
    const id = st.nextId.dep++;
    const src = o.rollbackTo ? st.deployments.get(o.rollbackTo) : undefined;
    const dep: Deployment = {
      id, environmentId: e.id, commitSha: src?.dep.commitSha ?? `${(id * 2654435761 >>> 0).toString(16).padStart(8, "0")}${"ab12cd34ef56ab78cd90".repeat(2)}`.slice(0, 40),
      commitMessage: src?.dep.commitMessage ?? "Update product copy on the landing page", commitAuthor: src?.dep.commitAuthor ?? "Maya Chen",
      trigger: o.rollbackTo ? "rollback" : p.buildMode === "actions" ? "actions" : "manual",
      triggeredBy: me().username, status: "queued", error: "", rollbackOf: o.rollbackTo ?? 0,
      createdAt: new Date().toISOString(), startedAt: null, finishedAt: null, canRollback: false,
    };
    const rec: DeployRecord = { dep, slug, env, lines: [], offsets: [], images: src?.images ?? [], compose: composeFor(p, env), listeners: new Set(), timers: [] };
    st.deployments.set(id, rec);
    refreshEnvs(st, p);
    simulate(rec, { rollback: !!o.rollbackTo, fail: slug === "status-page" });
    emitChange();
    return rec;
  }

  /** Seeds a deploy that is in progress when the server starts, so the live log has something to show. */
  function startSeededRun() {
    if (st.scenario === "empty" || !project("ledger-api")) return;
    const rec = newDeployment("ledger-api", "prod");
    rec.dep.commitMessage = "Add pagination to the ledger entries endpoint";
    rec.dep.commitAuthor = "Tomas Reyes";
    rec.dep.trigger = "push";
    // Slower than a normal run so there is time to look at it.
    rec.timers.forEach(clearTimeout);
    rec.timers = [];
    simulate(rec, { slow: 6 });
  }
  startSeededRun();

  // ---------------------------------------------------------------- SSE
  function openStream(req: IncomingMessage, res: ServerResponse) {
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache, no-transform", Connection: "keep-alive", "X-Accel-Buffering": "no" });
    res.write(": ok\n\n");
    const beat = setInterval(() => res.write(": keep-alive\n\n"), 15_000);
    const closers: (() => void)[] = [() => clearInterval(beat)];
    req.on("close", () => closers.forEach((f) => f()));
    return {
      send: (event: string, data: unknown, id?: number) => res.write(`${id !== undefined ? `id: ${id}\n` : ""}event: ${event}\ndata: ${JSON.stringify(data)}\n\n`),
      onClose: (f: () => void) => closers.push(f),
    };
  }

  function deployLog(req: IncomingMessage, res: ServerResponse, rec: DeployRecord) {
    const s = openStream(req, res);
    let sent = 0;
    const resume = Number(req.headers["last-event-id"]) || 0;
    while (sent < rec.lines.length && rec.offsets[sent]! <= resume) sent++;
    const flush = () => {
      while (sent < rec.lines.length) {
        const end = Math.min(sent + 400, rec.lines.length);
        s.send("log", { offset: rec.offsets[end - 1], text: rec.lines.slice(sent, end).join("\n") + "\n" }, rec.offsets[end - 1]);
        sent = end;
      }
    };
    flush();
    if (finished(rec.dep.status)) {
      s.send("done", rec.dep);
      res.end();
      return;
    }
    const l = (ev: "log" | "done") => {
      flush();
      if (ev === "done") {
        s.send("done", rec.dep);
        res.end();
      }
    };
    rec.listeners.add(l);
    s.onClose(() => rec.listeners.delete(l));
  }

  function serviceLog(req: IncomingMessage, res: ServerResponse, svc: Service) {
    const s = openStream(req, res);
    let n = 0;
    let offset = 0;
    const burst = (count: number) => {
      const text = Array.from({ length: count }, () => serviceLogLine(svc.name, n++)).join("\n") + "\n";
      offset += Buffer.byteLength(text);
      s.send("log", { offset, text }, offset);
    };
    burst(200);
    const t = setInterval(() => burst(1 + (n % 3)), 700);
    s.onClose(() => clearInterval(t));
  }

  // ---------------------------------------------------------------- routes
  type Ctx = { m: string[]; q: URLSearchParams; body: Record<string, unknown>; req: IncomingMessage; res: ServerResponse };
  type Handler = (c: Ctx) => Result | "handled";
  const routes: [string, RegExp, Handler][] = [];
  const on = (method: string, path: string, h: Handler) => routes.push([method, new RegExp(`^${path.replace(/:\w+/g, "([^/]+)")}$`), h]);

  on("GET", "/state", () => json({
    phase: st.phase, baseDomain: BASE_DOMAIN, version: "0.1.0",
    ...(st.phase === "install_app" ? { installUrl: "https://github.com/apps/shiplet-mock/installations/new" } : {}),
    ...(st.phase === "ready" ? { user: { id: me().id, login: me().username, role: me().role, allProjects: me().allProjects, kind: me().kind } } : {}),
  } satisfies State));
  on("POST", "/login", ({ body }) => {
    const name = String(body.username ?? "").trim().toLowerCase();
    if (name === "ratelimit") return { status: 429, json: { error: "Too many attempts. Wait a minute and try again." }, headers: { "Retry-After": "60" } };
    const m = st.users.find((u) => u.user.username === name && u.user.kind === "password");
    if (!m || m.disabled || !m.hasPassword || body.password !== MOCK_PASSWORD) return fail(401, "wrong username or password");
    signIn(m);
    return empty();
  });
  on("POST", "/invite/check", ({ body }) => {
    const m = st.users.find((u) => u.token && u.token === body.token && u.inviteExpires > Date.now() && !u.hasPassword);
    return m ? json({ username: m.user.username, role: m.user.role }) : fail(404, "This invite link does not work.");
  });
  on("POST", "/invite/accept", ({ body }) => {
    const m = st.users.find((u) => u.token && u.token === body.token && u.inviteExpires > Date.now() && !u.hasPassword);
    if (!m) return fail(404, "This invite link does not work.");
    const pw = String(body.password ?? "");
    if (pw.length < 12) return fail(422, "Some values are not valid.", { password: "use at least 12 characters" });
    if (Buffer.byteLength(pw) > 72) return fail(422, "Some values are not valid.", { password: "use at most 72 bytes" });
    m.hasPassword = true;
    m.token = "";
    m.inviteExpires = 0;
    signIn(m);
    return empty();
  });
  on("GET", "/me", () => json(pub(meRow())));
  on("POST", "/me/password", ({ body }) => {
    if (me().kind === "github") return fail(403, "This account signs in with GitHub and has no password.");
    if (body.current !== MOCK_PASSWORD) return fail(422, "Some values are not valid.", { current: "that is not your current password" });
    const pw = String(body.password ?? "");
    if (pw.length < 12) return fail(422, "Some values are not valid.", { password: "use at least 12 characters" });
    return empty();
  });

  on("GET", "/users", () => json(st.users.map(pub)));
  on("POST", "/users", ({ body, req }) => {
    const b = body as unknown as UserInput;
    const username = String(b.username ?? "").trim();
    if (!/^[A-Za-z0-9._-]{2,39}$/.test(username)) return fail(422, "Some values are not valid.", { username: "use 2 to 39 letters, digits, dashes, underscores or dots" });
    if (b.role !== "admin" && b.role !== "developer") return fail(422, "Some values are not valid.", { role: "choose admin or developer" });
    if (st.users.some((u) => u.user.username.toLowerCase() === username.toLowerCase())) return fail(409, "That username is taken.");
    const dev = b.role === "developer";
    const m: MockUser = {
      user: {
        id: st.nextId.user++, username, role: b.role, kind: "password", allProjects: dev ? !!b.allProjects : true,
        projectIds: dev && !b.allProjects ? (b.projectIds ?? []) : [], createdAt: new Date().toISOString(), lastLoginAt: null,
      },
      disabled: false, hasPassword: false, token: "", inviteExpires: 0,
    };
    st.users.push(m);
    return json(inviteFor(m, req), 201);
  });
  on("PATCH", "/users/:id", ({ m, body }) => {
    const t = userById(m[1]);
    if (!t) return fail(404, "person not found");
    if (t.user.role === "owner") return fail(403, "The owner cannot be changed.");
    if (t.user.id === me().id && (body.role !== undefined || body.disabled !== undefined)) return fail(403, "You cannot change your own role or disable yourself.");
    if (body.role === "admin" || body.role === "developer") t.user.role = body.role;
    if (typeof body.allProjects === "boolean") t.user.allProjects = body.allProjects;
    if (Array.isArray(body.projectIds)) t.user.projectIds = body.projectIds as number[];
    if (t.user.role === "admin") { t.user.allProjects = true; t.user.projectIds = []; }
    if (typeof body.disabled === "boolean") t.disabled = body.disabled;
    return json(pub(t));
  });
  on("DELETE", "/users/:id", ({ m }) => {
    const t = userById(m[1]);
    if (!t) return fail(404, "person not found");
    if (t.user.role === "owner" || t.user.id === me().id) return fail(403, "That person cannot be removed.");
    st.users = st.users.filter((u) => u !== t);
    return empty();
  });
  on("POST", "/users/:id/invite", ({ m, req }) => {
    const t = userById(m[1]);
    if (!t) return fail(404, "person not found");
    if (t.user.role === "owner") return fail(403, "The owner signs in with GitHub.");
    return json(inviteFor(t, req));
  });
  on("POST", "/setup/unlock", ({ body }) => {
    if (body.code !== "123456") return fail(403, "wrong code");
    st.phase = "create_app";
    return empty();
  });
  on("POST", "/setup/manifest", ({ body }) => json({
    action: "/__mock/github-app",
    manifest: JSON.stringify({ name: "Shiplet", url: "https://shiplet.example", organization: body.organization ?? null }),
  }));
  on("POST", "/logout", () => { st.phase = "login"; return empty(); });

  on("GET", "/repos", () => json({ repos: st.repos, syncing: st.syncing, installUrl: "https://github.com/apps/shiplet-mock/installations/new" }));
  on("POST", "/repos/sync", () => {
    st.syncing = true;
    emitChange();
    setTimeout(() => { st.syncing = false; emitChange(); }, 2500);
    return empty(202);
  });
  on("POST", "/repos/:id/scan", ({ m }) => { st.scanPolls.set(Number(m[1]), 0); return empty(202); });
  on("GET", "/repos/:id/scan", ({ m }) => {
    const id = Number(m[1]);
    const polls = (st.scanPolls.get(id) ?? 2) + 1;
    st.scanPolls.set(id, polls);
    if (polls < 3) return json({ status: "pending" });
    const r = scanFor(id);
    return "error" in r ? json({ status: "failed", error: r.error }) : json({ status: "done", result: r });
  });

  on("GET", "/projects", () => json(st.projects.filter(canSee).map(view)));
  on("POST", "/projects", ({ body }) => {
    const b = body as unknown as ProjectCreate;
    if (project(b.slug)) return fail(422, "Some values are not valid.", { slug: "already used" });
    if (!/^[a-z0-9-]+$/.test(b.slug)) return fail(422, "Some values are not valid.", { slug: "use lowercase letters, numbers and dashes" });
    const repo = st.repos.find((r) => r.id === b.repoId);
    if (!repo) return fail(422, "Some values are not valid.", { repoId: "unknown repository" });
    const id = st.projects.length + 1;
    const p: Project = {
      id, slug: b.slug, repoFullName: repo.fullName, defaultBranch: repo.defaultBranch, buildMode: b.buildMode, createdAt: new Date().toISOString(),
      ...(b.composeFile ? { composeFile: b.composeFile } : {}), services: [],
      envs: (["prod", "dev"] as const).map((name) => ({ id: st.nextId.env++, name, branch: name === "prod" ? (b.branch ?? repo.defaultBranch) : "dev", enabled: name === "prod", authUser: "", liveDeploymentId: 0, routes: [], pendingChanges: false })),
    };
    p.services = b.services.map((s) => ({ root: ".", context: ".", ...s, id: st.nextId.svc++, projectId: id }));
    st.projects.push(p);
    repo.projects.push(p.slug);
    for (const env of ["prod", "dev"] as const) {
      const vars: EnvVar[] = (b.vars ?? []).filter((v) => (v.env ?? "prod") === env).map((v) => ({
        id: st.nextId.var++, serviceId: p.services.find((s) => s.name === v.service)?.id ?? 0, key: v.key,
        buildTime: v.buildTime ?? /^(NEXT_PUBLIC_|VITE_)/.test(v.key), public: /^(NEXT_PUBLIC_|VITE_)/.test(v.key), empty: v.value === "", updatedAt: new Date().toISOString(),
      }));
      st.vars.set(`${p.slug}/${env}`, vars);
    }
    if (b.deploy !== false && b.buildMode === "server") newDeployment(p.slug, "prod");
    // Contract: mainService is always sent. The mock checks that it names a web service.
    void (b.mainService ?? defaultMainService(p.services));
    emitChange();
    return json(view(p), 201);
  });
  on("GET", "/projects/:slug", ({ m }) => { const p = project(m[1]!); return p ? json(view(p)) : fail(404, "project not found"); });
  on("PATCH", "/projects/:slug", ({ m, body }) => {
    const p = project(m[1]!);
    if (!p) return fail(404, "project not found");
    if (body.buildMode === "server" || body.buildMode === "actions") p.buildMode = body.buildMode;
    if (typeof body.composeFile === "string") {
      const file = body.composeFile.trim();
      if (/^\/|\.\./.test(file)) return fail(422, "Some values are not valid.", { composeFile: "use a path inside the repository" });
      if (file !== (p.composeFile ?? "")) {
        if (file) p.composeFile = file;
        else delete p.composeFile;
        pend(p.slug);
      }
    }
    emitChange();
    return json(view(p));
  });
  on("DELETE", "/projects/:slug", ({ m, body }) => {
    const p = project(m[1]!);
    if (!p) return fail(404, "project not found");
    if (body.confirm !== p.slug) return fail(422, "Type the project name to confirm.", { confirm: "does not match" });
    st.projects = st.projects.filter((x) => x !== p);
    for (const [id, r] of st.deployments) {
      if (r.slug !== p.slug) continue;
      r.timers.forEach(clearTimeout);
      st.deployments.delete(id);
    }
    st.repos.forEach((r) => (r.projects = r.projects.filter((s) => s !== p.slug)));
    emitChange();
    return empty(202);
  });
  on("POST", "/projects/:slug/services", ({ m, body }) => {
    const p = project(m[1]!);
    if (!p) return fail(404, "project not found");
    const input = body as unknown as ServiceInput;
    if (p.services.some((s) => s.name === input.name)) return fail(422, "Some values are not valid.", { name: "already used" });
    const s: Service = { root: ".", context: ".", ...input, id: st.nextId.svc++, projectId: p.id! };
    p.services.push(s);
    pend(p.slug);
    emitChange();
    return json(s, 201);
  });
  on("PUT", "/projects/:slug/services/:id", ({ m, body }) => {
    const p = project(m[1]!);
    const i = p?.services.findIndex((s) => s.id === Number(m[2])) ?? -1;
    if (!p || i < 0) return fail(404, "service not found");
    const input = body as unknown as ServiceInput;
    if (p.services.some((s, k) => k !== i && s.name === input.name)) return fail(422, "Some values are not valid.", { name: "already used" });
    p.services[i] = { root: ".", context: ".", ...input, id: p.services[i]!.id, projectId: p.id! };
    pend(p.slug);
    emitChange();
    return json(p.services[i]);
  });
  on("DELETE", "/projects/:slug/services/:id", ({ m }) => {
    const p = project(m[1]!);
    if (!p) return fail(404, "project not found");
    p.services = p.services.filter((s) => s.id !== Number(m[2]));
    pend(p.slug);
    emitChange();
    return empty();
  });
  on("GET", "/projects/:slug/workflow", ({ m }) => json({
    path: ".github/workflows/shiplet.yml",
    content: `name: Shiplet\non:\n  push:\n    branches: [main, dev]\npermissions:\n  contents: read\n  packages: write\n  id-token: write\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n      - uses: shiplet/action@0f3c9e2a7b1d4c58a6e90f1b2d3c4e5f6a7b8c9d\n        with:\n          project: ${m[1]}\n`,
    commitUrl: `https://github.com/${project(m[1]!)?.repoFullName}/new/main?filename=.github/workflows/shiplet.yml`,
    runsUrl: `https://github.com/${project(m[1]!)?.repoFullName}/actions`,
  }));

  on("PATCH", "/projects/:slug/envs/:env", ({ m, body }) => {
    const p = project(m[1]!);
    const e = p?.envs.find((x) => x.name === m[2]);
    if (!p || !e) return fail(404, "environment not found");
    if (typeof body.branch === "string") {
      if (!body.branch.trim()) return fail(422, "Some values are not valid.", { branch: "cannot be empty" });
      e.branch = body.branch;
    }
    if (typeof body.authUser === "string") e.authUser = body.authUser;
    if (typeof body.enabled === "boolean") {
      e.enabled = body.enabled;
      if (body.enabled) {
        enableEnv(st, p.slug, e.name);
        newDeployment(p.slug, e.name);
      }
    }
    refreshEnvs(st, p);
    emitChange();
    return json(e);
  });
  on("GET", "/projects/:slug/envs/:env/vars", ({ m }) => json(st.vars.get(`${m[1]}/${m[2]}`) ?? []));
  on("PUT", "/projects/:slug/envs/:env/vars", ({ m, body }) => {
    const key = `${m[1]}/${m[2]}`;
    const list = st.vars.get(key) ?? [];
    const serviceId = Number(body.serviceId ?? 0);
    for (const v of (body.vars as { key: string; value?: string; buildTime?: boolean }[] | undefined) ?? []) {
      const pub = /^(NEXT_PUBLIC_|VITE_)/.test(v.key);
      const row: EnvVar = { id: st.nextId.var++, serviceId, key: v.key, buildTime: v.buildTime ?? pub, public: pub, empty: (v.value ?? "x") === "", updatedAt: new Date().toISOString() };
      const i = list.findIndex((x) => x.serviceId === serviceId && x.key === v.key);
      if (i >= 0) list[i] = { ...row, id: list[i]!.id };
      else list.push(row);
    }
    st.vars.set(key, list);
    st.pending.add(key);
    emitChange();
    return json(list);
  });
  on("POST", "/projects/:slug/envs/:env/vars/:id/reveal", ({ m }) => {
    const v = (st.vars.get(`${m[1]}/${m[2]}`) ?? []).find((x) => x.id === Number(m[3]));
    return v ? json({ value: `mock-value-of-${v.key.toLowerCase()}` }) : fail(404, "not found");
  });
  on("DELETE", "/projects/:slug/envs/:env/vars/:id", ({ m }) => {
    const key = `${m[1]}/${m[2]}`;
    st.vars.set(key, (st.vars.get(key) ?? []).filter((v) => v.id !== Number(m[3])));
    st.pending.add(key);
    emitChange();
    return empty();
  });
  on("POST", "/projects/:slug/envs/:env/routes", ({ m, body }) => {
    const p = project(m[1]!);
    const e = p?.envs.find((x) => x.name === m[2]);
    if (!p || !e) return fail(404, "environment not found");
    const host = String(body.host ?? "").toLowerCase();
    if (st.projects.some((q) => q.envs.some((x) => x.routes.some((r) => r.host === host && r.path === (body.path ?? ""))))) return fail(422, "Some values are not valid.", { host: "already used" });
    const r = { id: st.nextId.route++, environmentId: e.id, serviceId: Number(body.serviceId), host, path: String(body.path ?? ""), custom: true };
    e.routes.push(r);
    emitChange();
    return json(r, 201);
  });
  on("DELETE", "/projects/:slug/envs/:env/routes/:id", ({ m }) => {
    const e = project(m[1]!)?.envs.find((x) => x.name === m[2]);
    if (e) e.routes = e.routes.filter((r) => r.id !== Number(m[3]));
    emitChange();
    return empty();
  });
  on("GET", "/dns-check", ({ q }) => {
    const host = q.get("host") ?? "";
    const expected = ["198.51.100.7"];
    if (host.includes("cf")) return json({ ok: false, expected, found: ["104.21.5.9", "172.67.1.3"], proxied: true });
    if (host.includes("bad")) return json({ ok: false, expected, found: ["203.0.113.9"], proxied: false });
    if (host.includes("none")) return json({ ok: false, expected, found: [], proxied: false });
    return json({ ok: true, expected, found: expected, proxied: false });
  });

  on("GET", "/projects/:slug/envs/:env/deployments", ({ m, q }) => {
    const before = Number(q.get("before")) || Infinity;
    const limit = Math.min(Number(q.get("limit")) || 20, 100);
    const list = [...st.deployments.values()]
      .filter((r) => r.slug === m[1] && r.env === m[2] && r.dep.id < before)
      .sort((a, b) => b.dep.id - a.dep.id)
      .slice(0, limit)
      .map((r) => r.dep);
    return json(list);
  });
  on("POST", "/projects/:slug/envs/:env/deployments", ({ m, body }) => {
    const p = project(m[1]!);
    const e = p?.envs.find((x) => x.name === m[2]);
    if (!p || !e) return fail(404, "environment not found");
    if (!e.enabled) return fail(409, "This environment is off.");
    const busy = [...st.deployments.values()].find((r) => r.slug === p.slug && r.env === e.name && !finished(r.dep.status) && r.dep.status !== "queued");
    if (busy) return fail(409, "A deploy is already running for this environment.");
    return json(newDeployment(p.slug, e.name, { rollbackTo: typeof body.rollbackTo === "number" ? body.rollbackTo : undefined }).dep, 201);
  });
  on("GET", "/deployments/:id", ({ m }) => { const r = st.deployments.get(Number(m[1])); return r ? json(detail(r)) : fail(404, "deployment not found"); });
  on("POST", "/deployments/:id/cancel", ({ m }) => {
    const r = st.deployments.get(Number(m[1]));
    if (!r) return fail(404, "deployment not found");
    if (finished(r.dep.status)) return fail(409, "This deploy has already finished.");
    r.timers.forEach(clearTimeout);
    appendLines(r, ["\x1b[33mCanceled.\x1b[0m"]);
    finish(r, "canceled");
    return empty(202);
  });
  on("GET", "/deployments/:id/log", ({ m, req, res }) => {
    const r = st.deployments.get(Number(m[1]));
    if (!r) return fail(404, "deployment not found");
    deployLog(req, res, r);
    return "handled";
  });
  on("GET", "/projects/:slug/envs/:env/services/:sid/logs", ({ m, req, res }) => {
    const s = project(m[1]!)?.services.find((x) => x.id === Number(m[3]));
    if (!s) return fail(404, "service not found");
    serviceLog(req, res, s);
    return "handled";
  });
  on("GET", "/projects/:slug/envs/:env/services/:sid/runs", ({ m }) => json(st.runs.get(Number(m[3])) ?? []));
  on("POST", "/projects/:slug/envs/:env/services/:sid/runs", ({ m }) => {
    const sid = Number(m[3]);
    const run: JobRun = { id: st.nextId.run++, trigger: "manual", exitCode: null, startedAt: new Date().toISOString(), finishedAt: null };
    st.runs.set(sid, [run, ...(st.runs.get(sid) ?? [])]);
    st.jobLogs.set(run.id, "Loading orders\n");
    setTimeout(() => { run.exitCode = 0; run.finishedAt = new Date().toISOString(); st.jobLogs.set(run.id, "Loading orders\nBuilding report\n\x1b[32mDone\x1b[0m\n"); emitChange(); }, 4000);
    emitChange();
    return empty(202);
  });
  on("GET", "/job-runs/:id/log", ({ m }) => ({ status: 200, text: st.jobLogs.get(Number(m[1])) ?? "", headers: { "Content-Type": "text/plain" } }));

  on("GET", "/server", () => {
    const info = serverInfo(st);
    const visible = new Set(st.projects.filter(canSee).map((p) => p.slug));
    return json({ ...info, services: info.services.filter((c) => visible.has(c.project ?? "")) });
  });
  on("POST", "/server/cleanup", () => { setTimeout(emitChange, 500); return empty(202); });
  on("GET", "/events", ({ req, res }) => {
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
    res.write(": ok\n\n");
    eventClients.add(res);
    const beat = setInterval(() => res.write(": keep-alive\n\n"), 15_000);
    req.on("close", () => { eventClients.delete(res); clearInterval(beat); });
    return "handled";
  });

  /** The same rules the server enforces: admin-only routes answer 403, and a project you cannot see answers 404. */
  function authorize(method: string, api: string): Result | null {
    if (isAdmin()) return null;
    const adminOnly = api.startsWith("/users") || api === "/server/cleanup" || (method === "DELETE" && /^\/projects\/[^/]+$/.test(api));
    if (adminOnly) return fail(403, "Only admins can do that.");
    const slug = /^\/projects\/([^/]+)/.exec(api)?.[1];
    const dep = /^\/deployments\/(\d+)/.exec(api)?.[1];
    const target = slug ?? (dep ? st.deployments.get(Number(dep))?.slug : undefined);
    const p = target ? project(target) : undefined;
    if (target && p && !canSee(p)) return fail(404, "not found");
    return null;
  }

  // ---------------------------------------------------------------- plumbing
  const readBody = (req: IncomingMessage) =>
    new Promise<Record<string, unknown>>((resolve) => {
      const chunks: Buffer[] = [];
      req.on("data", (c: Buffer) => chunks.push(c));
      req.on("end", () => {
        try { resolve(chunks.length ? JSON.parse(Buffer.concat(chunks).toString()) : {}); } catch { resolve({}); }
      });
    });

  const page = () => `<!doctype html><meta charset=utf-8><title>Mock scenarios</title><body style="font:15px system-ui;max-width:32rem;margin:3rem auto;padding:0 1rem"><h1>Shiplet mock</h1><p>Scenario now: <b>${st.scenario}</b>. Setup code: 123456.</p><ul>${
    ["normal", "offline", "caddy-down", "empty", "locked", "create_app", "install_app", "login"].map((s) => `<li><a href="/__mock/scenario/${s}">${s}</a></li>`).join("")
  }</ul><p>Signed in as: <b>${me().username}</b> (${me().role}). View as: ${
    (["owner", "admin", "developer"] as const).map((r) => `<a href="/__mock/role/${r}">${r}</a>`).join(" | ")
  }</p><p>Sign-in password for password users (sam-okafor, priya-nair): <code>${MOCK_PASSWORD}</code>. Username <code>ratelimit</code> answers 429.</p><p>Open invites: ${
    st.users.filter((u) => u.token).map((u) => `<a href="/invite#${u.token}">${u.user.username}</a>`).join(", ") || "none"
  }</p><p><a href="/">Open the dashboard</a></p>`;

  return {
    name: "shiplet-mock-api",
    apply: "serve",
    configureServer(server) {
      server.middlewares.use(async (req, res, next) => {
        const url = new URL(req.url ?? "/", "http://mock");
        const path = url.pathname;

        if (path === "/__mock") { res.setHeader("Content-Type", "text/html"); res.end(page()); return; }
        if (path.startsWith("/__mock/scenario/")) {
          reset(path.slice("/__mock/scenario/".length) as Scenario);
          res.writeHead(302, { Location: "/" }).end();
          return;
        }
        if (path.startsWith("/__mock/role/")) {
          const r = path.slice("/__mock/role/".length);
          if (r === "owner" || r === "admin" || r === "developer") { role = r; st.meId = ROLE_USER[r]; st.phase = "ready"; }
          res.writeHead(302, { Location: "/" }).end();
          return;
        }
        if (path === "/__mock/github-app") { st.phase = "install_app"; res.writeHead(302, { Location: "/" }).end(); return; }
        if (path === "/auth/login") { st.phase = "ready"; st.meId = ROLE_USER.owner; res.writeHead(302, { Location: "/" }).end(); return; }
        if (path === "/auth/installed") { st.phase = "login"; res.writeHead(302, { Location: "/" }).end(); return; }
        if (!path.startsWith("/api/")) return next();

        const api = path.slice(4);
        const gated = st.phase !== "ready" && !["/state", "/setup/unlock", "/setup/manifest", "/login", "/invite/check", "/invite/accept"].includes(api);
        if (gated) { res.writeHead(401, { "Content-Type": "application/json" }).end(JSON.stringify({ error: "sign in first" })); return; }

        const denied = authorize(req.method ?? "GET", api);
        if (denied) {
          res.writeHead(denied.status ?? 403, { "Content-Type": "application/json" }).end(JSON.stringify(denied.json));
          return;
        }

        for (const [method, re, handler] of routes) {
          if (req.method !== method) continue;
          const m = re.exec(api);
          if (!m) continue;
          const body = method === "GET" ? {} : await readBody(req);
          const out = handler({ m, q: url.searchParams, body, req, res });
          if (out === "handled") return;
          // Small delay so loading states are visible.
          await new Promise((r) => setTimeout(r, 120));
          if (out.json !== undefined) {
            res.writeHead(out.status ?? 200, { "Content-Type": "application/json", ...out.headers }).end(JSON.stringify(out.json));
          } else if (out.text !== undefined) {
            res.writeHead(out.status ?? 200, out.headers ?? {}).end(out.text);
          } else {
            res.writeHead(out.status ?? 204).end();
          }
          return;
        }
        res.writeHead(404, { "Content-Type": "application/json" }).end(JSON.stringify({ error: "no such endpoint" }));
      });
    },
  };
}
