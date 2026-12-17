import { useMutation, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { CircleCheck, CircleX } from "lucide-react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { ServiceState } from "@/components/status";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Confirm } from "@/components/ui/confirm";
import { Badge, EmptyState, ErrorState, LoadingRows, Notice, PageHeader, Time } from "@/components/ui/misc";
import { isAdmin, useMe } from "@/lib/access";
import { api } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { bytes } from "@/lib/format";
import { queryClient, serverQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { ServerService } from "@/lib/types";
import { cn } from "@/lib/utils";

const columns: ColumnDef<ServerService>[] = [
  {
    id: "project",
    accessorFn: (c) => `${c.project} ${c.service}`,
    header: ({ column }) => <SortableHeader column={column} title="Service" />,
    cell: ({ row }) => {
      const c = row.original;
      return (
        <span className="block min-w-0 truncate">
          <Link to="/p/$slug" params={{ slug: c.project ?? "" }} search={envToSearch(c.env ?? "prod")} className="font-medium hover:underline">{c.project}</Link>
          <span className="text-muted-foreground"> / {c.service}</span>
        </span>
      );
    },
  },
  {
    id: "env",
    accessorFn: (c) => c.env ?? "",
    header: ({ column }) => <SortableHeader column={column} title="Environment" />,
    cell: ({ row }) => <Badge tone={row.original.env === "dev" ? "warn" : "neutral"}>{row.original.env === "dev" ? "Dev" : "Production"}</Badge>,
  },
  {
    id: "state",
    accessorFn: (c) => c.state ?? "",
    header: ({ column }) => <SortableHeader column={column} title="State" />,
    cell: ({ row }) => <ServiceState state={row.original.state ?? "exited"} />,
  },
  {
    id: "cpu",
    accessorFn: (c) => c.cpuPercent ?? 0,
    header: ({ column }) => <SortableHeader column={column} title="CPU" />,
    cell: ({ row }) => <span className="font-mono text-xs">{(row.original.cpuPercent ?? 0).toFixed(1)}%</span>,
    meta: { className: "w-24" },
  },
  {
    id: "memory",
    accessorFn: (c) => c.memory ?? 0,
    header: ({ column }) => <SortableHeader column={column} title="Memory" />,
    cell: ({ row }) => <span className="font-mono text-xs">{bytes(row.original.memory ?? 0)}</span>,
    meta: { className: "w-28" },
  },
];

export function ServerPage() {
  const q = useQuery(serverQuery);
  const me = useMe();
  const admin = isAdmin(me);
  const cleanup = useMutation({
    mutationFn: () => api.post("/server/cleanup"),
    onSuccess: () => {
      toast("Cleanup started.");
      void queryClient.invalidateQueries({ queryKey: ["server"] });
    },
  });

  if (q.isPending) return (<><PageHeader title="Server" /><LoadingRows rows={3} h="h-24" /></>);
  if (q.isError) return (<><PageHeader title="Server" /><ErrorState error={q.error} onRetry={() => void q.refetch()} /></>);
  const s = q.data;
  const scoped = !!me && !me.allProjects;

  return (
    <>
      <PageHeader title="Server" sub={<>Last cleanup <Time at={s.lastCleanup} /></>}>
        {admin && (
          <Confirm
            trigger={<Button variant="outline" pending={cleanup.isPending} disabled={!s.workerOnline}>Clean up now</Button>}
            title="Clean up the server?"
            description="Removes unused images and old build cache to free disk space. Running services and the versions you can roll back to are kept. A build in progress may be slower afterwards."
            confirmLabel="Clean up"
            onConfirm={() => cleanup.mutateAsync()}
          />
        )}
      </PageHeader>

      <div className="mb-4 grid grid-cols-1 gap-4 sm:grid-cols-2">
        <Health ok={s.workerOnline} name="Worker" okText="Online. Deploys and jobs are running." badText="Offline. Deploys and scheduled jobs are paused." />
        <Health ok={s.caddyRunning} name="Caddy" okText="Running. Sites are reachable." badText="Not running. Sites are unreachable." />
      </div>

      <div className="mb-4 grid grid-cols-1 gap-4 md:grid-cols-2">
        <Meter title="Memory" used={s.memoryUsed} total={s.memoryTotal} />
        <Meter title="Disk" used={s.diskUsed} total={s.diskTotal} />
      </div>

      <div className="mb-6 grid grid-cols-1 gap-4 sm:grid-cols-2">
        <Stat title="Images" value={bytes(s.imagesBytes)} sub="Built and pulled images on this server" />
        <Stat title="Build cache" value={bytes(s.buildCacheBytes)} sub="Speeds up builds, safe to remove" />
      </div>

      <section aria-labelledby="containers">
        <div className="mb-3 flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="containers" className="text-base font-semibold">Containers</h2>
          <span className="text-xs text-muted-foreground">{s.services.length} running or stopped</span>
        </div>
        {scoped && <Notice tone="info" className="mb-3">You only see containers for the projects you have access to.</Notice>}
        <DataTable
          label="Containers"
          columns={columns}
          data={s.services}
          searchPlaceholder="Search containers"
          getRowId={(c) => `${c.project}/${c.env}/${c.service}`}
          initialSorting={[{ id: "project", desc: false }]}
          empty={<EmptyState title="No containers">Nothing is deployed yet.</EmptyState>}
        />
      </section>
    </>
  );
}

function Stat({ title, value, sub }: { title: string; value: string; sub: string }) {
  return (
    <Card className="gap-1 py-4">
      <CardHeader className="gap-0"><CardDescription>{title}</CardDescription></CardHeader>
      <CardContent>
        <p className="text-xl font-semibold">{value}</p>
        <p className="text-xs text-muted-foreground">{sub}</p>
      </CardContent>
    </Card>
  );
}

function Health({ ok, name, okText, badText }: { ok: boolean; name: string; okText: string; badText: string }) {
  return (
    <Card className={cn("py-4", !ok && "border-danger/50 bg-danger-bg")}>
      <CardContent className="flex items-start gap-3">
        {ok ? <CircleCheck className="mt-0.5 size-5 text-live" aria-hidden /> : <CircleX className="mt-0.5 size-5 text-danger" aria-hidden />}
        <div>
          <CardTitle className="text-base">{name}</CardTitle>
          <p className="mt-0.5 text-sm text-muted-foreground">{ok ? okText : badText}</p>
        </div>
      </CardContent>
    </Card>
  );
}

function Meter({ title, used, total }: { title: string; used: number; total: number }) {
  const pct = total > 0 ? Math.round((used / total) * 100) : 0;
  const tight = pct >= 85;
  return (
    <Card className="gap-1 py-4">
      <CardHeader className="gap-0">
        <div className="flex items-baseline justify-between gap-2">
          <CardDescription>{title}</CardDescription>
          <p className={cn("text-sm font-semibold", tight && "text-danger")}>{pct}%{tight && " used, getting full"}</p>
        </div>
      </CardHeader>
      <CardContent>
        <p className="text-xl font-semibold">{bytes(used)} <span className="text-sm font-normal text-muted-foreground">of {bytes(total)}</span></p>
        <div role="meter" aria-label={`${title} used`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct} className="mt-2 h-2 overflow-hidden rounded-full bg-muted">
          <div className={cn("h-full rounded-full", tight ? "bg-danger" : "bg-foreground/70")} style={{ width: `${pct}%` }} />
        </div>
      </CardContent>
    </Card>
  );
}
