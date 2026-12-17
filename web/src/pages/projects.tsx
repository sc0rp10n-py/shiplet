import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowUpRight, GitBranch, Plus } from "lucide-react";
import { StatusBadge } from "@/components/status";
import { buttonVariants } from "@/components/ui/button";
import { Badge, EmptyState, ErrorState, LoadingRows, PageHeader, Panel, Time } from "@/components/ui/misc";
import { primaryRoute, routeUrl } from "@/lib/env";
import { firstLine, shortSha } from "@/lib/format";
import { projectsQuery, reposQuery } from "@/lib/queries";
import { isRunning, type Environment } from "@/lib/types";

export function ProjectsPage() {
  const projects = useQuery(projectsQuery);
  const repos = useQuery(reposQuery);
  const notImported = (repos.data?.repos ?? []).filter((r) => r.projects.length === 0 && !r.archived);

  return (
    <>
      <PageHeader title="Projects" sub={projects.data ? `${projects.data.length} ${projects.data.length === 1 ? "project" : "projects"}` : undefined}>
        <Link to="/import" className={buttonVariants({ variant: "primary" })}>
          <Plus aria-hidden /> Import a repository
        </Link>
      </PageHeader>

      {projects.isPending ? (
        <LoadingRows rows={3} h="h-[84px]" />
      ) : projects.isError ? (
        <ErrorState error={projects.error} onRetry={() => void projects.refetch()} />
      ) : projects.data.length === 0 ? (
        <EmptyState
          title="No projects yet"
          action={<Link to="/import" className={buttonVariants({ variant: "primary" })}>Import your first repository</Link>}
        >
          Pick a repository and Shiplet will find the services in it, set up an address, and deploy on every push.
        </EmptyState>
      ) : (
        <Panel>
          <ul className="divide-y divide-line">
            {projects.data.map((p) => (
              <li key={p.slug} className="grid grid-cols-1 gap-x-6 gap-y-3 px-3.5 py-3 md:grid-cols-[minmax(0,1fr)_minmax(0,1.3fr)_minmax(0,1.3fr)]">
                <div className="min-w-0">
                  <Link to="/p/$slug" params={{ slug: p.slug }} className="text-[15px] font-semibold hover:underline">
                    {p.slug}
                  </Link>
                  <p className="mt-0.5 flex items-center gap-1 text-[13px] text-muted">
                    <GitBranch className="size-3.5 shrink-0" aria-hidden />
                    <span className="truncate">{p.repoFullName}</span>
                  </p>
                  <p className="mt-1 text-xs text-muted">
                    {p.services.length} {p.services.length === 1 ? "service" : "services"}
                    {p.buildMode === "actions" && " · GitHub Actions"}
                  </p>
                </div>
                {(["prod", "dev"] as const).map((name) => (
                  <EnvCell key={name} name={name} env={p.envs.find((e) => e.name === name)} />
                ))}
              </li>
            ))}
          </ul>
        </Panel>
      )}

      {notImported.length > 0 && (
        <section className="mt-8" aria-labelledby="not-imported">
          <h2 id="not-imported" className="text-[13px] font-semibold">
            Not imported
          </h2>
          <p className="mb-2 text-[13px] text-muted">New repositories Shiplet can read but has no project for.</p>
          <ul className="divide-y divide-line rounded-lg border border-line">
            {notImported.slice(0, 6).map((r) => (
              <li key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-2 text-[13px]">
                <span className="min-w-0 flex-1 basis-48 truncate">{r.fullName}</span>
                {r.private && <Badge>Private</Badge>}
                <span className="text-muted">
                  pushed <Time at={r.pushedAt} />
                </span>
                <Link to="/import" search={{ repo: r.id }} className="text-accent underline underline-offset-2 hover:no-underline">
                  Import
                </Link>
              </li>
            ))}
          </ul>
          {notImported.length > 6 && (
            <p className="mt-2 text-[13px] text-muted">
              and {notImported.length - 6} more in <Link to="/import" className="underline">Import</Link>
            </p>
          )}
        </section>
      )}
    </>
  );
}

function EnvCell({ name, env }: { name: "prod" | "dev"; env: Environment | undefined }) {
  const label = name === "prod" ? "Production" : "Dev";
  if (!env || !env.enabled) {
    return (
      <div className="min-w-0 text-[13px]">
        <p className="text-xs font-medium text-muted">{label}</p>
        <p className="mt-1 text-muted">Off</p>
      </div>
    );
  }
  const live = env.live;
  const latest = env.latest;
  const shown = live ?? latest;
  const route = primaryRoute(env);
  const deploying = latest && isRunning(latest.status) ? latest : undefined;
  const failedAfterLive = latest?.status === "failed" && live && latest.id !== live.id;
  return (
    <div className="min-w-0 text-[13px]">
      <p className="flex items-center gap-2 text-xs font-medium text-muted">
        {label} <span className="mono font-normal">{env.branch}</span>
      </p>
      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-0.5">
        {deploying && !live ? <StatusBadge status={deploying.status} /> : live ? <StatusBadge status="live" /> : latest ? <StatusBadge status={latest.status} /> : <span className="text-muted">Nothing deployed</span>}
        {deploying && live && (
          <Link to="/deployments/$id" params={{ id: deploying.id }} className="inline-flex items-center gap-1 text-info underline-offset-2 hover:underline">
            <StatusBadge status={deploying.status} className="font-normal" />
          </Link>
        )}
        {failedAfterLive && (
          <Link to="/deployments/$id" params={{ id: latest.id }} className="text-danger underline-offset-2 hover:underline">
            Latest deploy failed
          </Link>
        )}
      </div>
      {shown && (
        <p className="mt-1 truncate text-muted">
          <span className="text-ink">{firstLine(shown.commitMessage) || "No message"}</span>
        </p>
      )}
      {shown && (
        <p className="text-xs text-muted">
          <span className="mono">{shortSha(shown.commitSha)}</span> · <Time at={shown.createdAt} />
        </p>
      )}
      {route && live && (
        <a href={routeUrl(route)} target="_blank" rel="noreferrer noopener" className="mt-1 inline-flex max-w-full items-center gap-0.5 text-accent hover:underline">
          <span className="truncate">{route.host}</span>
          <ArrowUpRight className="size-3.5 shrink-0" aria-hidden />
        </a>
      )}
    </div>
  );
}
