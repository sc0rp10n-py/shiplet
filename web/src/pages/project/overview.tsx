import { useMutation, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { ArrowUpRight } from "lucide-react";
import { DataTable } from "@/components/DataTable";
import { DeployButton } from "@/components/DeployActions";
import { ServiceState, StatusBadge, type ServiceStateValue } from "@/components/status";
import { Button, buttonVariants } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Badge, Notice, Panel, PanelHead, Time } from "@/components/ui/misc";
import { api } from "@/lib/api";
import { envPath, queryClient, serverQuery } from "@/lib/queries";
import { envToSearch, routeUrl } from "@/lib/env";
import { bytes, duration, firstLine, shortSha } from "@/lib/format";
import { isRunning, type Service } from "@/lib/types";
import { useProject } from "./context";

export function OverviewTab() {
  const { project, env, envData } = useProject();
  const server = useQuery(serverQuery);
  const enable = useMutation({
    mutationFn: () => api.patch(`${envPath(project.slug, env)}`, { enabled: true }),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ["project", project.slug] }),
  });

  if (!envData || !envData.enabled) {
    return (
      <Panel className="px-4 py-6">
        <h2 className="font-semibold">Dev is off</h2>
        <p className="mt-1 max-w-lg text-[13px] text-muted-foreground">
          Turn it on to deploy the <span className="mono">{envData?.branch ?? "dev"}</span> branch to its own address, with its own values and data. Production is not touched.
        </p>
        <Confirm
          trigger={<Button className="mt-3">Turn on dev</Button>}
          title="Turn on dev?"
          description={<>Shiplet deploys the latest commit of <span className="mono">{envData?.branch ?? "dev"}</span> right away. Values for dev start empty, so add them first if the app needs them.</>}
          confirmLabel="Turn on and deploy"
          onConfirm={() => enable.mutateAsync()}
        />
      </Panel>
    );
  }

  const live = envData.live;
  const latest = envData.latest;
  const deploying = latest && isRunning(latest.status) ? latest : undefined;
  const failed = latest?.status === "failed" && latest.id !== live?.id ? latest : undefined;
  const states = (server.data?.services ?? []).filter((s) => s.project === project.slug && s.env === env);
  // Do not claim "Not running" before the server has answered, or when it cannot tell us.
  const serverKnown = server.isSuccess && server.data.workerOnline;
  const stateOf = (name: string): ServiceStateValue => {
    if (!live) return "none";
    if (server.isPending) return "checking";
    if (!serverKnown) return "unknown";
    return states.find((x) => x.service === name)?.state ?? "none";
  };

  const serviceColumns: ColumnDef<Service>[] = [
    {
      id: "name",
      header: "Service",
      cell: ({ row }) => {
        const s = row.original;
        return (
          <div className="min-w-0">
            <Link to="/p/$slug/services/$serviceId" params={{ slug: project.slug, serviceId: s.id }} search={envToSearch(env)} className="font-medium hover:underline">{s.name}</Link>
            <p className="text-xs text-muted-foreground">{s.type}{s.framework ? ` · ${s.framework}` : ""}{s.port ? ` · port ${s.port}` : ""}</p>
          </div>
        );
      },
    },
    {
      id: "state",
      header: "Status",
      cell: ({ row }) => {
        const s = row.original;
        return s.type === "job" ? <span className="text-muted-foreground">Runs <span className="mono">{s.schedule || "on demand"}</span></span> : <ServiceState state={stateOf(s.name)} />;
      },
    },
    {
      id: "usage",
      header: "Usage",
      cell: ({ row }) => {
        const s = row.original;
        const st = states.find((x) => x.service === s.name);
        return <span className="text-xs text-muted-foreground">{st && s.type !== "job" ? `${bytes(st.memory ?? 0)} · ${(st.cpuPercent ?? 0).toFixed(1)}% CPU` : ""}</span>;
      },
    },
    {
      id: "link",
      header: () => <span className="sr-only">Open</span>,
      cell: ({ row }) => (
        <Link to="/p/$slug/services/$serviceId" params={{ slug: project.slug, serviceId: row.original.id }} search={envToSearch(env)} className="text-link hover:underline">
          {row.original.type === "job" ? "Runs" : "Logs"}
        </Link>
      ),
      meta: { className: "w-20 text-right" },
    },
  ];

  return (
    <div className="flex flex-col gap-4">
      {envData.pendingChanges && (
        <Notice
          tone="warn"
          title="Redeploy to apply"
          action={<DeployButton slug={project.slug} env={env} buildMode={project.buildMode} variant="outline" pendingChanges />}
        >
          Values or settings changed after the live version started. The running containers still use the old ones.
        </Notice>
      )}
      {deploying && (
        <Notice tone="info" title={`${firstLine(deploying.commitMessage)} is ${deploying.status === "queued" ? "waiting to start" : "deploying"}`} action={<Link to="/deployments/$id" params={{ id: deploying.id }} className={buttonVariants({ size: "sm", variant: "outline" })}>Watch</Link>}>
          {live ? "The current version keeps serving until the new one is healthy." : "Nothing is live yet."}
        </Notice>
      )}
      {failed && !deploying && (
        <Notice tone="danger" title="The latest deploy failed" action={<Link to="/deployments/$id" params={{ id: failed.id }} className={buttonVariants({ size: "sm", variant: "outline" })}>See why</Link>}>
          {live ? <>Version <span className="mono">{shortSha(live.commitSha)}</span> is still live.</> : "Nothing is live in this environment."}
        </Notice>
      )}

      <Panel>
        <PanelHead title="Live version">
          {!envData.pendingChanges && <DeployButton slug={project.slug} env={env} buildMode={project.buildMode} />}
        </PanelHead>
        <div className="grid grid-cols-1 gap-x-8 gap-y-4 p-3.5 md:grid-cols-2">
          {live ? (
            <div className="min-w-0">
              <p className="flex items-center gap-2">
                <StatusBadge status="live" />
                <Link to="/deployments/$id" params={{ id: live.id }} className="mono text-[13px] text-link hover:underline">{shortSha(live.commitSha)}</Link>
              </p>
              <p className="mt-1.5 font-medium">{firstLine(live.commitMessage)}</p>
              <p className="text-[13px] text-muted-foreground">
                {live.triggeredBy || live.commitAuthor} · live <Time at={live.finishedAt ?? live.createdAt} />
                {live.startedAt && live.finishedAt && <> · took {duration(live.startedAt, live.finishedAt)}</>}
              </p>
            </div>
          ) : (
            <div>
              <p className="font-medium">Nothing is live yet</p>
              <p className="text-[13px] text-muted-foreground">Deploy the latest commit of <span className="mono">{envData.branch}</span> to get an address.</p>
            </div>
          )}
          <div className="min-w-0">
            <p className="text-xs font-medium text-muted-foreground">Addresses</p>
            {envData.routes.length === 0 ? (
              <p className="mt-1 text-[13px] text-muted-foreground">None yet. They appear after the first deploy.</p>
            ) : (
              <ul className="mt-1 flex flex-col gap-1">
                {envData.routes.map((r) => {
                  const svc = project.services.find((s) => s.id === r.serviceId);
                  return (
                    <li key={r.id} className="flex flex-wrap items-center gap-x-2 text-[13px]">
                      <a href={routeUrl(r)} target="_blank" rel="noreferrer noopener" className="inline-flex items-center gap-0.5 text-link hover:underline">
                        {r.host}{r.path && r.path !== "/" ? r.path : ""}
                        <ArrowUpRight className="size-3.5" aria-hidden />
                      </a>
                      <span className="text-muted-foreground">{svc?.name}</span>
                      {r.custom && <Badge>Custom domain</Badge>}
                    </li>
                  );
                })}
              </ul>
            )}
            {envData.authUser && <p className="mt-2 text-xs text-muted-foreground">Password protected for <span className="mono">{envData.authUser}</span>.</p>}
          </div>
        </div>
      </Panel>

      <section aria-labelledby="services-h" className="flex flex-col gap-2">
        <h2 id="services-h" className="text-sm font-semibold">Services</h2>
        <DataTable label="Services" columns={serviceColumns} data={project.services} getRowId={(s) => String(s.id)} />
      </section>
    </div>
  );
}
