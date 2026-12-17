import { useQuery } from "@tanstack/react-query";
import { getRouteApi, Link, Outlet, useNavigate } from "@tanstack/react-router";
import { GitBranch } from "lucide-react";
import { buttonVariants } from "@/components/ui/button";
import { Badge, ErrorState, Notice, Skeleton } from "@/components/ui/misc";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ApiError } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { projectQuery, stateQuery } from "@/lib/queries";
import type { EnvName } from "@/lib/types";
import { cn } from "@/lib/utils";
import { ProjectContext } from "./context";

const route = getRouteApi("/p/$slug");

const tabs = [
  { to: "/p/$slug", label: "Overview", exact: true },
  { to: "/p/$slug/deployments", label: "Deployments" },
  { to: "/p/$slug/env", label: "Environment variables" },
  { to: "/p/$slug/domains", label: "Domains" },
  { to: "/p/$slug/services", label: "Services" },
  { to: "/p/$slug/settings", label: "Settings" },
] as const;

export function ProjectLayout() {
  const { slug } = route.useParams();
  const { env: envParam } = route.useSearch();
  const env: EnvName = envParam === "dev" ? "dev" : "prod";
  const navigate = useNavigate();
  const q = useQuery(projectQuery(slug));
  const state = useQuery(stateQuery);

  if (q.isPending) {
    return (
      <div className="flex flex-col gap-4" role="status" aria-label="Loading">
        <Skeleton className="h-8 w-56" />
        <Skeleton className="h-9 w-72" />
        <Skeleton className="h-40 w-full" />
      </div>
    );
  }
  if (q.isError) {
    const missing = q.error instanceof ApiError && q.error.status === 404;
    return missing ? (
      <Notice tone="warn" title="Project not found" action={<Link to="/" className={buttonVariants({ size: "sm", variant: "outline" })}>All projects</Link>}>
        There is no project called <span className="mono">{slug}</span>. It may have been deleted.
      </Notice>
    ) : (
      <ErrorState error={q.error} onRetry={() => void q.refetch()} />
    );
  }

  const project = q.data;
  const envData = project.envs.find((e) => e.name === env);
  const search = envToSearch(env);
  const setEnv = (next: EnvName) =>
    void navigate({ search: ((prev: Record<string, unknown>) => ({ ...prev, ...envToSearch(next), ...(next === "prod" ? { env: undefined } : {}) })) as never });

  return (
    <ProjectContext.Provider value={{ project, env, envData, baseDomain: state.data?.baseDomain ?? "" }}>
      {/* A thin bar across the top of the window, so the environment is visible even when scrolled. */}
      <div aria-hidden className={cn("fixed inset-x-0 top-0 z-40 h-1", env === "prod" ? "bg-foreground" : "hatch-dev")} />
      <div className="mb-4 flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
        <div className="min-w-0">
          <h1 className="text-xl font-semibold leading-tight">{project.slug}</h1>
          <p className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted-foreground">
            <a href={`https://github.com/${project.repoFullName}`} target="_blank" rel="noreferrer noopener" className="inline-flex items-center gap-1 hover:text-foreground hover:underline">
              <GitBranch className="size-3.5" aria-hidden />
              {project.repoFullName}
            </a>
            <Badge>{project.buildMode === "actions" ? "Built on GitHub Actions" : "Built on this server"}</Badge>
          </p>
        </div>
        <Tabs value={env} onValueChange={(v) => setEnv(v as EnvName)}>
          <TabsList aria-label="Environment">
            {(["prod", "dev"] as const).map((n) => {
              const e = project.envs.find((x) => x.name === n);
              return (
                <TabsTrigger
                  key={n}
                  value={n}
                  className={cn(
                    "gap-2 px-3",
                    n === "prod" && "data-[state=active]:bg-foreground data-[state=active]:text-background dark:data-[state=active]:border-transparent dark:data-[state=active]:bg-foreground dark:data-[state=active]:text-background",
                    n === "dev" && "data-[state=active]:border-warn/50 data-[state=active]:bg-warn-bg data-[state=active]:text-warn dark:data-[state=active]:border-warn/50 dark:data-[state=active]:bg-warn-bg dark:data-[state=active]:text-warn",
                  )}
                >
                  {n === "prod" ? "Production" : "Dev"}
                  <span className="mono text-[11px] font-normal opacity-80">{e ? (e.enabled ? e.branch : "off") : ""}</span>
                </TabsTrigger>
              );
            })}
          </TabsList>
        </Tabs>
      </div>

      <nav aria-label="Project" className="-mx-4 mb-4 overflow-x-auto border-b px-4 md:mx-0 md:px-0">
        <ul className="flex min-w-max gap-1">
          {tabs.map((t) => (
            <li key={t.to}>
              <Link
                to={t.to}
                params={{ slug }}
                search={search}
                activeOptions={{ exact: "exact" in t }}
                className="relative flex h-10 items-center rounded-md px-3 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground data-[status=active]:text-foreground data-[status=active]:after:absolute data-[status=active]:after:inset-x-3 data-[status=active]:after:bottom-[-1px] data-[status=active]:after:h-0.5 data-[status=active]:after:bg-foreground"
              >
                {t.label}
              </Link>
            </li>
          ))}
        </ul>
      </nav>
      <p className={cn("mb-4 text-sm", env === "dev" ? "text-warn" : "text-muted-foreground")} aria-live="polite">
        {env === "prod"
          ? "You are looking at production. Changes here affect what visitors see."
          : "You are looking at dev. Changes here do not touch production."}
      </p>
      <Outlet />
    </ProjectContext.Provider>
  );
}
