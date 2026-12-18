# Shiplet

Deploy your Git repos to your own server. Connect GitHub, import a repo, and
every push goes live with HTTPS on its own subdomain. Everything runs with
Docker Compose.

- **Any repo layout:** one app, a monorepo, or frontend, backend and scripts in
  separate folders. Next.js, React (Vite), FastAPI, Flask and Fastify need no
  Dockerfile. Anything else works with your own Dockerfile or Compose file.
- **No downtime:** the new version starts next to the old one and gets traffic
  only after its health check passes. If it fails, the old one keeps running.
- **Two environments:** `main` goes to production, `dev` to a second live copy
  with its own values and data.
- **Builds where you want:** on the server, or in GitHub Actions.
- **Small:** one Go binary in two containers, SQLite, no extra services.

It is made for one server and a small team. There is no cluster.

## Install

You need a Linux server with Docker Compose v2, `git`, `make` and `bash`, ports
80 and 443 open, and a domain.

**1. DNS.** Point `*.example.com` at the server with an A record.

**2. Caddy.** Shiplet publishes sites through a small Caddy setup that other
projects on the server can share. If it is not running yet:

```bash
git clone https://github.com/sc0rp10n-py/caddy.git /opt/caddy
make -C /opt/caddy init EMAIL=you@example.com
make -C /opt/caddy up
```

Then let Linux hand over new connections when Caddy reloads. Without this, a
visitor who connects at the exact moment of a deploy can get an error:

```bash
echo 'net.ipv4.tcp_migrate_req = 1' > /etc/sysctl.d/60-caddy-reload.conf
sysctl -p /etc/sysctl.d/60-caddy-reload.conf
```

**3. Shiplet.**

```bash
git clone https://github.com/sc0rp10n-py/shiplet.git /opt/shiplet && cd /opt/shiplet
make init DOMAIN=example.com
make up
```

`make up` prints an address and a one-time code. Open the address, enter the
code, and follow the steps: create your own GitHub App (two clicks, read-only
access to code), install it on the repos you want, and log in. That GitHub account becomes the
owner. Nobody else can log in with GitHub; add other people under **People**.

## Deploy a project

1. Choose **Import** and pick a repo.
2. Check the services Shiplet found. Each has a type:

   | Type | Use it for | On deploy |
   |---|---|---|
   | Web | Sites and APIs | Swapped without downtime |
   | Worker | Queues, bots, long-running scripts | Stopped, then replaced |
   | Job | Scheduled scripts | The next run uses the new version |
   | Data | Databases from your Compose file | Left alone unless its config changes |

3. Pick the `.env` files Shiplet found in the repo, or paste your own, for production and for dev.
4. Deploy.

Your app must listen on `0.0.0.0` and on the port in `$PORT`. The templates
take care of that.

**`shiplet.json`.** Put this file in the repo root and Shiplet uses it at
import instead of guessing: services, folders, ports, commands, schedules, or
just the Compose file to deploy. You can still change everything on the import
page.

```json
{
  "$schema": "https://raw.githubusercontent.com/sc0rp10n-py/shiplet/main/schema/shiplet.schema.json",
  "services": [
    { "name": "web", "root": "frontend", "framework": "nextjs", "port": 3000 },
    { "name": "api", "root": "backend", "framework": "fastapi", "port": 8000, "healthPath": "/health" }
  ]
}
```

Use either `services` or `compose` (`{ "compose": "compose.prod.yaml" }`), not
both. Mistakes such as an unknown field make the scan (or the deploy) fail with
a message instead of being ignored.

After import the file keeps working. Every production deploy that starts from
the repo (a push, **Deploy** in the dashboard, GitHub Actions) applies the
settings it lists to the services of the same name, so a push can change a port
or a command. Only the fields the file sets are changed, and they win over the
dashboard until you remove them from the file. It never adds or removes a
service, or changes its type; it tells you in the deploy log when the file and
the project differ. Rollbacks, the redeploy after you change a setting in the
dashboard, and dev deploys leave the settings alone. Values and secrets never go in this file. To have
your coding agent write it for you, install the skill:

```bash
npx skills add sc0rp10n-py/shiplet --skill shiplet-config
```

or copy [skills/shiplet-config](skills/shiplet-config) into `~/.claude/skills/`
(or your project's `.claude/skills/`), then ask: "add a shiplet config".

Ports are the container's own, so projects never clash on them: Shiplet gives
each web service its own loopback port and Caddy routes the domain to it.

**Addresses.** The main web service gets `myapp.example.com`, others
`myapp-api.example.com`, and dev `myapp-dev.example.com`. You can add your own
domains, or put a service on a path such as `/api/*`.

**Your own Compose file.** Pick it during import. Shiplet replaces published
ports, sets limits, and refuses options that reach the host, such as
`privileged` or the Docker socket. To allow one for a project you trust, edit
`/etc/shiplet/policy.yml` on the server; see
[policy.example.yml](policy.example.yml). A service that only names an image
which another service builds (`image: app-worker:latest` next to a `build:`
that produces the same tag) runs that build instead of pulling the name from a
registry.

**Values.** They are encrypted. The Environment tab hides them until you pick
"show" on one, and the server logs each time. Turn on "available at
build" for those the build needs. Anything named `NEXT_PUBLIC_` or `VITE_` ends
up in the browser, so never put a secret there.

**Env files after the import.** Shiplet reads the repository's `.env` files at
the import. After that the stored values are the source of truth, but a push
that edits an env file is picked up: each deploy from the repo compares the
files with the ones of the last deploy and stores what changed, for the
environment being deployed (`.env`, `.env.local` and `.env.production` for
production, `.env.development` for dev). Only changed lines count, so a value
you edited on the Environment tab stays until the file changes that name again.
A blank value never replaces anything, and a name removed from a file is not
deleted. One thing is applied on every deploy: a name Shiplet holds empty that
the file gives a value, since an empty value is not one anyone chose to keep.
The log lists the names, never the values. Names the files have that
Shiplet still has no value for are listed too. Rollbacks, the
redeploy after a settings change and Compose projects are skipped, because a
Compose project reads its `env_file` entries on every deploy. Use "Edit" on the
Environment tab to change a value by hand.

**When a service does not become healthy.** The deploy log shows the last
answer of its health path, for example `{"status":"degraded","db":false}`,
before the container's last output, because an app often explains itself there
while its own log stays quiet.

**Reaching services on the server.** Every service can resolve
`host.docker.internal` to the machine that runs Docker, the same name Docker
Desktop gives on a laptop, so `postgres://user:pw@host.docker.internal:5432/app`
works unchanged. A service that sets its own `host.docker.internal`, or shares
another container's network, is left alone. Inside a container `localhost` is
the container itself, so it never reaches a database on the server.

**Env files.** When you import, Shiplet lists the `.env` files committed to the
repo, in the root and in each service folder. A file in a service folder is
set for that service only, and a root file for every service. The name picks the
environment, and you can change it per file:

| File | Goes to |
|---|---|
| `.env`, `.env.local`, `.env.production`, `.env.prod` | Production |
| `.env.development`, `.env.dev` | Dev |
| `.env.test`, `.env.example` | Skipped, unless you pick an environment |

Add `.local` to any of them (`.env.production.local`) and it still counts.
Within a folder, files load in the order `.env`, `.env.local`, `.env.<mode>`,
`.env.<mode>.local`, and a later file replaces an earlier one. Shiplet has no
test environment, so `.env.test` is skipped by default. Example files hold
names only, so their values come in empty. The values are encrypted while the
repo is scanned, so they are never stored or shown in clear.

**Migrations.** Set a release command, for example `alembic upgrade head`. It
runs once per deploy, before the new version gets traffic. A rollback does not
undo it.

## Domains

**Your own domain for a project.** Open the project, choose **Domains**, and
add it, for example `shop.com` or `app.shop.com`. Set up DNS first: an A record
that points at the server, or a CNAME to the project's automatic address. The
domain works right away, and Caddy fetches its certificate (it retries if DNS
is not ready yet).

**The dashboard's address.** It is `shiplet.<your domain>` unless you set
another one:

1. Point the new name at the server, for example `deploy.example.com`.
2. Set `DASHBOARD_HOST=deploy.example.com` in `.env` and run `make up`.
3. On GitHub, open Settings → Developer settings → GitHub Apps → your Shiplet
   app, and replace the old address in Homepage URL, Callback URL, Setup URL
   and Webhook URL. Without this, login and push deploys stop working.

**Changing the base domain later.** Point `*.newdomain.com` at the server, set
`BASE_DOMAIN` in `.env`, run `make up`, and update the GitHub App as in step 3.
New projects get addresses under the new domain. Existing projects keep their
old automatic addresses; add new ones under **Domains**.

## People

The owner and admins can add people under **People**. Each person gets a role:

| Role | Can |
|---|---|
| Admin | Everything: delete projects, clean up the server, add and remove people, plus all a developer can do |
| Developer | Import repos, deploy, roll back, run jobs, read logs, and change values, services and domains, in every project or only the ones you pick. A developer limited to some projects gets each project they import. Cannot delete projects, clean up the server or manage people |

Adding someone gives you a one-time invite link, valid for 7 days. Send it to
them; they open it and choose a password. If they lose the link or forget the
password, make a new link from the same page. That also signs them out
everywhere. The owner always logs in with GitHub and cannot be changed or
removed.

## Build in GitHub Actions

Useful when the server is small. In the project's settings, switch builds to
GitHub Actions and commit the workflow file through the link shown there. It
builds the images, pushes them to GitHub's registry, and tells Shiplet to
deploy them. No secrets are stored in the repo: GitHub signs a short-lived
token that proves which repo and branch is calling.

## Everyday commands

| Command | |
|---|---|
| `make update` | Pull the latest version and restart. Your apps keep running |
| `make logs` | Follow Shiplet's own logs |
| `make backup` | Save the database and keys to `backups/` |
| `make restore FILE=...` | Restore them |
| `make down` | Stop Shiplet. Your apps keep running |

> [!IMPORTANT]
> Backups hold your encryption keys, so store them safely. They do **not**
> include your apps' databases or uploads. Back those up yourself.

Settings are in `.env`, with comments. Run `make up` after a change.

## How it works

```text
GitHub ──webhook──▶ web ──queue (SQLite)──▶ worker ──▶ Docker
Browser ─────────▶  │                        │
                    no Docker, can only      builds, starts containers,
                    encrypt secrets          updates Caddy
```

The web process is the part exposed to the internet, so it is not root, has no
access to Docker, and cannot decrypt your values. The worker can, and listens on
no port.

That limits the damage of a bug in the dashboard, but does not remove it: whoever
controls the dashboard can still deploy code that reads a project's values. Also
remember that everything you deploy shares one kernel. Only deploy repos you
trust.

## Good to know

- **Builds use memory.** They are capped at 2 GB by default, so use a server
  with 4 GB or more, or build in GitHub Actions.
- **Two versions run at once** for a few seconds during a deploy. Web services
  need memory for both, and database changes should work with the old code too.
- **HTTP/1.1 clients** that open a new connection at the exact moment of a swap
  can see it closed and need to retry. Browsers use HTTP/2 and are not affected.
- **Calls between services** inside a project may reach a container that is
  still starting during a swap. Retry them.
- **Cloudflare:** set SSL mode to *Full (strict)*, and follow the Caddy setup's
  notes on proxy mode.

## Development

```bash
make dev       # dashboard with mock data on http://localhost:5173
make test      # unit tests
make test-e2e CADDY_DIR=../caddy   # real deploys in a throwaway Docker box
make test-stack CADDY_DIR=../caddy # the whole app there, with a fake GitHub
```

| Folder | |
|---|---|
| `cmd/shiplet` | Commands: `web`, `worker`, `backup` and so on |
| `internal/rollout` | Deploy, swap, undo, recover |
| `internal/compose` | Compose rendering and safety rules |
| `internal/scan`, `templates` | Detecting frameworks, reading `shiplet.json`, and the Dockerfiles |
| `skills`, `schema` | The `shiplet-config` agent skill and the JSON schema of `shiplet.json` |
| `internal/auth`, `internal/github` | Login, GitHub App, webhooks |
| `internal/ci`, `action` | GitHub Actions builds |
| `web` | Dashboard |

## License

[MIT](LICENSE)
