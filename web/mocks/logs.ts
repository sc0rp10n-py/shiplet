// Fake build output. Colors use real ANSI codes so the log viewer is exercised.
const c = { r: "\x1b[31m", g: "\x1b[32m", y: "\x1b[33m", b: "\x1b[34m", cy: "\x1b[36m", d: "\x1b[90m", bold: "\x1b[1m", x: "\x1b[0m" };

export interface Stage {
  status: "fetching" | "building" | "releasing" | "rolling_out";
  lines: string[];
}

export function fetchLines(repo: string, sha: string, msg: string): string[] {
  return [
    `${c.bold}==> Fetching ${repo}@${sha.slice(0, 7)}${c.x}`,
    `${c.d}Updating mirror${c.x}`,
    "remote: Enumerating objects: 214, done.",
    "Receiving objects: 100% (214/214), 1.2 MiB | 8.4 MiB/s, done.",
    `Checked out ${c.cy}${sha.slice(0, 7)}${c.x} ${msg}`,
    `${c.bold}==> Checking the Compose file${c.x}`,
    `${c.g}ok${c.x} no blocked options`,
  ];
}

export function buildLines(services: string[], n = 60): string[] {
  const out: string[] = [];
  services.forEach((s, si) => {
    out.push(`${c.bold}==> Building ${s}${c.x}`);
    out.push(`#1 [${s} internal] load build definition from Dockerfile`);
    out.push(`#1 DONE 0.0s`);
    out.push(`#2 [${s} internal] load metadata for docker.io/library/node:22-slim`);
    out.push(`#2 DONE 0.8s`);
    out.push(`#3 [${s} 2/6] WORKDIR /app`);
    out.push(`#3 CACHED`);
    out.push(`#4 [${s} 3/6] COPY package.json package-lock.json ./`);
    out.push(`#4 DONE 0.1s`);
    out.push(`#5 [${s} 4/6] RUN npm ci`);
    for (let i = 0; i < n; i++) {
      const pkg = ["lodash", "react", "zod", "pino", "undici", "prisma", "esbuild", "sharp"][(i + si) % 8];
      out.push(`#5 ${(i * 0.31 + 1).toFixed(1)} ${i % 17 === 0 ? `${c.y}npm warn${c.x} deprecated ${pkg}@${1 + (i % 4)}.${i % 9}.0: use a newer version` : `${c.d}npm http fetch${c.x} GET 200 https://registry.npmjs.org/${pkg}-${i} ${20 + (i * 7) % 90}ms`}`);
    }
    out.push(`#5 31.2 added 1243 packages in 31s`);
    out.push(`#5 DONE 31.6s`);
    out.push(`#6 [${s} 5/6] RUN npm run build`);
    out.push(`#6 4.1 > ${s}@1.0.0 build`);
    out.push(`#6 4.1 > next build`);
    out.push(`#6 9.8   ${c.g}✓${c.x} Compiled successfully`);
    out.push(`#6 12.4  ${c.g}✓${c.x} Generating static pages (14/14)`);
    out.push(`#6 12.9 Route (app)                Size     First Load JS`);
    out.push(`#6 12.9 ┌ ○ /                      4.2 kB        96 kB`);
    out.push(`#6 12.9 ├ ƒ /cart                  2.9 kB        94 kB`);
    out.push(`#6 12.9 └ ƒ /products/[slug]       3.4 kB        95 kB`);
    out.push(`#6 DONE 13.2s`);
    out.push(`#7 exporting to image`);
    out.push(`#7 naming to shiplet-${s}:a1b2c3d done`);
    out.push(`#7 DONE 1.1s`);
  });
  return out;
}

export function failedBuildLines(service: string): string[] {
  return [
    `${c.bold}==> Building ${service}${c.x}`,
    "#5 [web 4/6] RUN npm ci",
    "#5 DONE 29.8s",
    "#6 [web 5/6] RUN npm run build",
    "#6 4.1 > next build",
    `#6 8.7 ${c.r}Failed to compile.${c.x}`,
    "#6 8.7",
    `#6 8.7 ${c.cy}./app/cart/page.tsx${c.x}:12:27`,
    `#6 8.7 ${c.r}Type error:${c.x} Cannot find module '../../lib/pricing' or its corresponding type declarations.`,
    "#6 8.7",
    "#6 ERROR: process \"/bin/sh -c npm run build\" did not complete successfully: exit code: 1",
    `${c.r}Build failed for ${service}.${c.x} Nothing was changed on the server.`,
  ];
}

export function releaseLines(service: string, cmd: string): string[] {
  return [
    `${c.bold}==> Release command for ${service}${c.x}`,
    `$ ${cmd}`,
    "Prisma schema loaded from prisma/schema.prisma",
    "14 migrations found in prisma/migrations",
    `${c.g}No pending migrations to apply.${c.x}`,
  ];
}

export function rolloutLines(services: string[]): string[] {
  const out = [`${c.bold}==> Rolling out${c.x}`];
  services.forEach((s, i) => {
    out.push(`Starting ${s}-green on 127.0.0.1:${20110 + i}`);
    out.push(`Health check ${s}: GET / ${c.g}200${c.x} (${38 + i * 9} ms)`);
  });
  out.push("Writing Caddy site file and reloading");
  out.push(`${c.g}Routes switched${c.x}`);
  out.push("Stopping old containers");
  out.push(`${c.bold}${c.g}==> Live${c.x}`);
  return out;
}

/** A very long build, to check that the viewer stays smooth. */
export function bigBuildLines(count: number): string[] {
  const out: string[] = [`${c.bold}==> Building web${c.x}`, "#5 [web 4/6] RUN pnpm install --frozen-lockfile"];
  for (let i = 0; i < count; i++) {
    const kind = i % 40;
    if (kind === 0) out.push(`#5 ${(i / 400).toFixed(1)} Progress: resolved ${i}, reused ${i - 3}, downloaded 3, added ${i - 3}`);
    else if (kind === 7) out.push(`#5 ${(i / 400).toFixed(1)} ${c.y}WARN${c.x} deprecated rimraf@3.0.2: Rimraf versions prior to v4 are no longer supported`);
    else out.push(`#5 ${(i / 400).toFixed(1)} ${c.d}+${c.x} pkg-${i} ${1 + (i % 5)}.${i % 12}.${i % 7} ${c.d}(${(i * 37) % 900} kB)${c.x}`);
  }
  out.push("#5 DONE 61.2s", `${c.r}Build failed for web.${c.x} The server ran out of memory during the build (exit code 137).`);
  return out;
}

export function serviceLogLine(service: string, n: number): string {
  const t = new Date().toISOString();
  const paths = ["/", "/cart", "/api/health", "/products/blue-mug", "/api/orders", "/static/app.js"];
  const code = n % 23 === 0 ? 500 : n % 11 === 0 ? 404 : 200;
  const col = code === 200 ? c.g : code === 404 ? c.y : c.r;
  if (service === "worker") return `${t} ${c.cy}worker${c.x} processed job ${1000 + n} in ${20 + (n * 13) % 400}ms`;
  return `${t} ${c.d}GET${c.x} ${paths[n % paths.length]} ${col}${code}${c.x} ${3 + (n * 7) % 120}ms`;
}
