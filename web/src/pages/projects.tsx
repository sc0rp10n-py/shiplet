import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import { ArrowUpRight, GitBranch, Plus } from "lucide-react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { StatusBadge } from "@/components/status";
import { buttonVariants } from "@/components/ui/button";
import { Badge, EmptyState, ErrorState, PageHeader, Panel, PanelHead, Time } from "@/components/ui/misc";
import { isAdmin, useMe } from "@/lib/access";
import { primaryRoute, routeUrl } from "@/lib/env";
import { firstLine, shortSha } from "@/lib/format";
import { projectsQuery, reposQuery } from "@/lib/queries";
import { isRunning, type Environment, type Project } from "@/lib/types";
import type { ColumnDef } from "@tanstack/react-table";

/** The newest deploy time across both environments, as an ISO string (it sorts correctly as text). */
function lastDeploy(p: Project): string {
  const times = p.envs.flatMap((e) => [e.latest?.createdAt, e.live?.createdAt]).filter((t): t is string => !!t);
  return times.sort().at(-1) ?? "";
}

function envText(env: Environment | undefined): string {
  if (!env || !env.enabled) return "off";
  const shown = env.live ?? env.latest;
  return [shown?.status, primaryRoute(env)?.host, shown ? firstLine(shown.commitMessage) : "nothing deployed"].filter(Boolean).join(" ");
}

export function ProjectsPage() {
  const me = useMe();
  const admin = isAdmin(me);
  const navigate = useNavigate();
  const projects = useQuery(projectsQuery);
  // Only admins can import, so only they need the list of repositories.
  const repos = useQuery({ ...reposQuery, enabled: admin });
  const notImported = (repos.data?.repos ?? []).filter((r) => r.projects.length === 0 && !r.archived);

  const columns: ColumnDef<Project>[] = [
    {
      id: "name",
      accessorFn: (p) => `${p.slug} ${p.repoFullName}`,
      header: ({ column }) => <SortableHeader column={column} title="Project" />,
      cell: ({ row }) => {
        const p = row.original;
        return (
          <div className="min-w-0">
            <Link to="/p/$slug" params={{ slug: p.slug }} className="font-medium hover:underline">
              {p.slug}
            </Link>
            <a
              href={`https://github.com/${p.repoFullName}`}
              target="_blank"
              rel="noreferrer noopener"
              className="mt-0.5 flex max-w-64 items-center gap-1 text-xs text-muted-foreground hover:text-foreground hover:underline"
            >
              <GitBranch className="size-3 shrink-0" aria-hidden />
              <span className="truncate">{p.repoFullName}</span>
            </a>
            <p className="mt-0.5 text-xs text-muted-foreground">
              {p.services.length} {p.services.length === 1 ? "service" : "services"}
              {p.buildMode === "actions" && " · GitHub Actions"}
            </p>
          </div>
        );
      },
    },
    {
      id: "prod",
      accessorFn: (p) => envText(p.envs.find((e) => e.name === "prod")),
      header: ({ column }) => <SortableHeader column={column} title="Production" />,
      cell: ({ row }) => <EnvCell env={row.original.envs.find((e) => e.name === "prod")} />,
    },
    {
      id: "dev",
      accessorFn: (p) => envText(p.envs.find((e) => e.name === "dev")),
      header: ({ column }) => <SortableHeader column={column} title="Dev" />,
      cell: ({ row }) => <EnvCell env={row.original.envs.find((e) => e.name === "dev")} />,
    },
    {
      id: "lastDeploy",
      accessorFn: lastDeploy,
      header: ({ column }) => <SortableHeader column={column} title="Last deploy" />,
      cell: ({ getValue }) => {
        const at = getValue<string>();
        return at ? <Time at={at} className="text-muted-foreground" /> : <span className="text-muted-foreground">Never</span>;
      },
      meta: { className: "w-32" },
    },
  ];

  return (
    <>
      <PageHeader title="Projects" sub={projects.data ? `${projects.data.length} ${projects.data.length === 1 ? "project" : "projects"}` : undefined}>
        {admin && (
          <Link to="/import" className={buttonVariants({ size: "sm" })}>
            <Plus aria-hidden /> Import
          </Link>
        )}
      </PageHeader>

      {projects.isError ? (
        <ErrorState error={projects.error} onRetry={() => void projects.refetch()} />
      ) : (
        <DataTable
          label="Projects"
          columns={columns}
          data={projects.data ?? []}
          loading={projects.isPending}
          searchPlaceholder="Search projects"
          initialSorting={[{ id: "lastDeploy", desc: true }]}
          getRowId={(p) => p.slug}
          onRowClick={(p) => void navigate({ to: "/p/$slug", params: { slug: p.slug } })}
          empty={
            admin ? (
              <EmptyState
                title="No projects yet"
                action={<Link to="/import" className={buttonVariants()}>Import your first repository</Link>}
              >
                Pick a repository and Shiplet will find the services in it, set up an address, and deploy on every push.
              </EmptyState>
            ) : (
              <EmptyState title="You have no projects yet">Ask an admin to give you access to a project. It will show up here.</EmptyState>
            )
          }
        />
      )}

      {admin && notImported.length > 0 && (
        <section className="mt-8" aria-labelledby="not-imported">
          <Panel>
            <PanelHead id="not-imported" title="Not imported">
              <span className="text-xs text-muted-foreground">New repositories Shiplet can read but has no project for.</span>
            </PanelHead>
            <ul className="divide-y">
              {notImported.slice(0, 6).map((r) => (
                <li key={r.id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-2 text-sm">
                  <span className="min-w-0 flex-1 basis-48 truncate">{r.fullName}</span>
                  {r.private && <Badge>Private</Badge>}
                  <span className="text-muted-foreground">
                    pushed <Time at={r.pushedAt} />
                  </span>
                  <Link to="/import" search={{ repo: r.id }} className="text-link underline underline-offset-2 hover:no-underline">
                    Import
                  </Link>
                </li>
              ))}
            </ul>
          </Panel>
          {notImported.length > 6 && (
            <p className="mt-2 text-sm text-muted-foreground">
              and {notImported.length - 6} more in <Link to="/import" className="underline">Import</Link>
            </p>
          )}
        </section>
      )}
    </>
  );
}

function EnvCell({ env }: { env: Environment | undefined }) {
  if (!env || !env.enabled) return <span className="text-muted-foreground">Off</span>;
  const live = env.live;
  const latest = env.latest;
  const shown = live ?? latest;
  const route = primaryRoute(env);
  const deploying = latest && isRunning(latest.status) ? latest : undefined;
  const failedAfterLive = latest?.status === "failed" && live && latest.id !== live.id;
  return (
    <div className="min-w-0 text-[13px]">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-0.5">
        {deploying && !live ? (
          <StatusBadge status={deploying.status} />
        ) : live ? (
          <StatusBadge status="live" />
        ) : latest ? (
          <StatusBadge status={latest.status} />
        ) : (
          <span className="text-muted-foreground">Nothing deployed</span>
        )}
        {deploying && live && (
          <Link to="/deployments/$id" params={{ id: deploying.id }} className="text-info underline-offset-2 hover:underline">
            <StatusBadge status={deploying.status} className="font-normal" />
          </Link>
        )}
        {failedAfterLive && (
          <Link to="/deployments/$id" params={{ id: latest.id }} className="text-destructive underline-offset-2 hover:underline">
            Latest deploy failed
          </Link>
        )}
      </div>
      {shown && (
        <p className="mt-0.5 max-w-64 truncate text-xs text-muted-foreground">
          <span className="mono">{shortSha(shown.commitSha)}</span> · {firstLine(shown.commitMessage) || "No message"}
        </p>
      )}
      {route && live && (
        <a href={routeUrl(route)} target="_blank" rel="noreferrer noopener" className="mt-0.5 inline-flex max-w-64 items-center gap-0.5 text-link hover:underline">
          <span className="truncate">{route.host}</span>
          <ArrowUpRight className="size-3.5 shrink-0" aria-hidden />
        </a>
      )}
    </div>
  );
}
