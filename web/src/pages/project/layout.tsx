import * as RadioGroupPrimitive from "@radix-ui/react-radio-group";
import { useQuery } from "@tanstack/react-query";
import { getRouteApi, Link, Outlet, useNavigate } from "@tanstack/react-router";
import { GitBranch } from "lucide-react";
import { Badge, ErrorState, Notice, Skeleton } from "@/components/ui/misc";
import { buttonVariants } from "@/components/ui/button";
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
      <Notice tone="warn" title="Project not found" action={<Link to="/" className={buttonVariants({ size: "sm" })}>All projects</Link>}>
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
      <div aria-hidden className={cn("fixed inset-x-0 top-0 z-40 h-1", env === "prod" ? "bg-ink" : "hatch-dev")} />
      <div className="mb-4 flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
        <div className="min-w-0">
          <p className="text-[13px] text-muted">
            <Link to="/" className="hover:text-ink hover:underline">Projects</Link>
          </p>
          <h1 className="text-[22px] font-semibold leading-tight">{project.slug}</h1>
          <p className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-[13px] text-muted">
            <a href={`https://github.com/${project.repoFullName}`} target="_blank" rel="noreferrer noopener" className="inline-flex items-center gap-1 hover:text-ink hover:underline">
              <GitBranch className="size-3.5" aria-hidden />
              {project.repoFullName}
            </a>
            <Badge>{project.buildMode === "actions" ? "Built on GitHub Actions" : "Built on this server"}</Badge>
          </p>
        </div>
        <RadioGroupPrimitive.Root
          value={env}
          onValueChange={(v) => setEnv(v as EnvName)}
          aria-label="Environment"
          className="inline-flex rounded-md border border-line-strong bg-surface p-0.5"
        >
          {(["prod", "dev"] as const).map((n) => {
            const e = project.envs.find((x) => x.name === n);
            return (
              <RadioGroupPrimitive.Item
                key={n}
                value={n}
                className={cn(
                  "flex h-8 items-center gap-2 rounded-[3px] px-3 text-[13px] font-medium text-muted hover:text-ink",
                  n === "prod" && "data-[state=checked]:bg-ink data-[state=checked]:text-bg",
                  n === "dev" && "data-[state=checked]:bg-warn data-[state=checked]:text-bg",
                )}
              >
                {n === "prod" ? "Production" : "Dev"}
                <span className="mono text-[11px] font-normal opacity-80">{e ? (e.enabled ? e.branch : "off") : ""}</span>
              </RadioGroupPrimitive.Item>
            );
          })}
        </RadioGroupPrimitive.Root>
      </div>

      <nav aria-label="Project" className="-mx-4 mb-5 overflow-x-auto border-b border-line px-4 md:mx-0 md:px-0">
        <ul className="flex min-w-max gap-5">
          {tabs.map((t) => (
            <li key={t.to}>
              <Link
                to={t.to}
                params={{ slug }}
                search={search}
                activeOptions={{ exact: "exact" in t }}
                className="relative flex h-10 items-center text-[13px] text-muted hover:text-ink data-[status=active]:font-semibold data-[status=active]:text-ink data-[status=active]:after:absolute data-[status=active]:after:inset-x-0 data-[status=active]:after:bottom-[-1px] data-[status=active]:after:h-0.5 data-[status=active]:after:bg-ink"
              >
                {t.label}
              </Link>
            </li>
          ))}
        </ul>
      </nav>
      <p className={cn("mb-4 text-[13px]", env === "dev" ? "text-warn" : "text-muted")} aria-live="polite">
        {env === "prod"
          ? "You are looking at production. Changes here affect what visitors see."
          : "You are looking at dev. Changes here do not touch production."}
      </p>
      <Outlet />
    </ProjectContext.Provider>
  );
}
