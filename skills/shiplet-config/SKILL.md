---
name: shiplet-config
description: Add or update a shiplet.json in a repo so Shiplet (the self-hosted deploy tool) knows its services, ports, commands and Compose file. Use when the user wants to deploy a project with Shiplet, asks for a Shiplet config, or says which port or folder each service uses. Like vercel.json, but for Shiplet.
---

# Shiplet config

`shiplet.json` sits in the repo root. When someone imports the repo in the
Shiplet dashboard, Shiplet reads it and fills in the services, ports and
commands from it instead of guessing. The person can still change anything on
the import page before deploying.

It is read at import. After that, every production deploy from the repo (a push,
Deploy in the dashboard, GitHub Actions) applies the settings it lists to the
services with the same name, so changing a port or command in the file and
pushing is enough. Only the fields the file sets change, and they win over the
dashboard. The file never adds or removes a service, or changes its type: for a
project that is already imported, add or remove services in the dashboard. A
mistake in the file fails the deploy with a message and the old version keeps
running.

## Steps

1. Look at the repo: folders with a `package.json`, `requirements.txt`,
   `pyproject.toml` or `Dockerfile`, and any `compose*.y*ml`. Read the code that
   starts each server to find the **port it really listens on** and whether it
   binds `0.0.0.0` (not `127.0.0.1`).
2. Pick the shape:
   - **Compose project** (the repo already has the Compose file to deploy):
     `{ "compose": "compose.yaml" }`. Shiplet takes the services from that file.
   - **Everything else:** a `services` list, one entry per thing to run.
3. Write `shiplet.json` at the repo root. Add
   `"$schema": "https://raw.githubusercontent.com/sc0rp10n-py/shiplet/main/schema/shiplet.schema.json"`
   so editors validate it.
4. Check it against the rules below. Do not invent fields: unknown ones make
   the import scan fail on purpose.
5. Tell the user to commit and push, then import (or rescan) in Shiplet.

Use **either** `compose` **or** `services`, never both.

## Service fields

Only `name` is always needed. Say only what differs from what Shiplet would
detect; leave the rest out.

| Field | Meaning |
|---|---|
| `name` | Lowercase letters, digits, single dashes, up to 30. Not ending in `-blue` or `-green`. Shows in addresses: `web` gets `myapp.example.com`, `api` gets `myapp-api.example.com` |
| `type` | `web` (public, needs `port`), `worker` (always running, no port), `job` (needs `schedule`), `data` (database, Compose only) |
| `framework` | `nextjs`, `react` (Vite), `flask`, `fastapi`, `fastify`, `node`, `python` need no Dockerfile. `dockerfile` uses the repo's own (set `dockerfile`). `image` is Compose only. Required unless Shiplet detects an app in `root` |
| `root` | Folder of the service, repo-relative, default `.` |
| `context` | Docker build context, default `root`. Use `.` for workspaces (pnpm, npm, yarn) so the root lockfile is in the build |
| `dockerfile` | Repo-relative path, only with `framework: "dockerfile"` |
| `port` | Port the app listens on **inside its container**. Required for `web`. Shiplet also passes it as `$PORT` |
| `healthPath` | Must answer 200 before traffic switches. Default `/` |
| `buildCommand`, `startCommand` | Default to the framework template's own |
| `releaseCommand` | Runs once per deploy before the new version gets traffic, e.g. `alembic upgrade head` |
| `schedule` | 5-field cron, jobs only: `0 3 * * *` |
| `watchPaths` | Rebuild the service only when files under these prefixes change. Needed in monorepos |
| `memoryMb`, `cpus` | Limits |

If `root` points at a folder Shiplet recognizes, the detected framework, port
and health path are the starting point and the config only overrides them. If
nothing is there, set `framework`.

## About ports

The port is the container's own port. Shiplet gives every web service its own
loopback port on the server and routes the domain to it, so two projects (or two
services) can both use 3000 without clashing. Never pick a port to avoid another
project. Do pick the port the code actually listens on, and make sure the app
binds `0.0.0.0` and honours `$PORT`.

## Environment values

Never put secrets or values in `shiplet.json`. They are entered in the Shiplet
dashboard, where they are encrypted. If the app needs some, list the variable
names for the user to add. Anything named `NEXT_PUBLIC_` or `VITE_` ends up in
the browser.

## Examples

One Next.js app (everything detected, so the config only pins what matters):

```json
{
  "$schema": "https://raw.githubusercontent.com/sc0rp10n-py/shiplet/main/schema/shiplet.schema.json",
  "services": [{ "name": "web", "framework": "nextjs", "port": 3000 }]
}
```

Frontend, API and a nightly job in one repo:

```json
{
  "$schema": "https://raw.githubusercontent.com/sc0rp10n-py/shiplet/main/schema/shiplet.schema.json",
  "services": [
    { "name": "web", "root": "frontend", "framework": "nextjs", "port": 3000 },
    {
      "name": "api",
      "root": "backend",
      "framework": "fastapi",
      "port": 8000,
      "healthPath": "/health",
      "releaseCommand": "alembic upgrade head"
    },
    {
      "name": "cleanup",
      "type": "job",
      "root": "scripts",
      "framework": "python",
      "schedule": "0 3 * * *",
      "startCommand": "python cleanup.py"
    }
  ]
}
```

pnpm workspace with a root lockfile:

```json
{
  "services": [
    { "name": "web", "root": "apps/web", "context": ".", "framework": "react", "watchPaths": ["apps/web", "packages/shared", "pnpm-lock.yaml"] },
    { "name": "api", "root": "apps/api", "context": ".", "framework": "node", "port": 4000, "startCommand": "node apps/api/index.js" }
  ]
}
```

Own Dockerfile:

```json
{ "services": [{ "name": "app", "framework": "dockerfile", "dockerfile": "docker/Dockerfile", "port": 8080 }] }
```

Compose project:

```json
{ "compose": "deploy/compose.prod.yaml" }
```
