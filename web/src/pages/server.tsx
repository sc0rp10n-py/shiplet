import { useMutation, useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { CircleCheck, CircleX } from "lucide-react";
import { ServiceState } from "@/components/status";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { EmptyState, ErrorState, LoadingRows, PageHeader, Panel, PanelHead, Time } from "@/components/ui/misc";
import { api } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { bytes } from "@/lib/format";
import { queryClient, serverQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import { cn } from "@/lib/utils";

export function ServerPage() {
  const q = useQuery(serverQuery);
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

  return (
    <>
      <PageHeader title="Server" sub={<>Last cleanup <Time at={s.lastCleanup} /></>}>
        <Confirm
          trigger={<Button variant="secondary" pending={cleanup.isPending} disabled={!s.workerOnline}>Clean up now</Button>}
          title="Clean up the server?"
          description="Removes unused images and old build cache to free disk space. Running services and the versions you can roll back to are kept. A build in progress may be slower afterwards."
          confirmLabel="Clean up"
          onConfirm={() => cleanup.mutateAsync()}
        />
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
        <Panel className="px-3.5 py-3">
          <p className="text-xs font-medium text-muted">Images</p>
          <p className="mt-0.5 text-xl font-semibold">{bytes(s.imagesBytes)}</p>
          <p className="text-xs text-muted">Built and pulled images on this server</p>
        </Panel>
        <Panel className="px-3.5 py-3">
          <p className="text-xs font-medium text-muted">Build cache</p>
          <p className="mt-0.5 text-xl font-semibold">{bytes(s.buildCacheBytes)}</p>
          <p className="text-xs text-muted">Speeds up builds, safe to remove</p>
        </Panel>
      </div>

      <Panel>
        <PanelHead title="Containers">
          <span className="text-xs text-muted">{s.services.length} running or stopped</span>
        </PanelHead>
        {s.services.length === 0 ? (
          <div className="p-3"><EmptyState title="No containers">Nothing is deployed yet.</EmptyState></div>
        ) : (
          <ul className="divide-y divide-line">
            {s.services.map((c) => (
              <li key={`${c.project}/${c.env}/${c.service}`} className="grid grid-cols-1 items-center gap-x-4 gap-y-0.5 px-3.5 py-2 text-[13px] sm:grid-cols-[minmax(0,1.5fr)_8rem_minmax(0,1fr)]">
                <p className="min-w-0 truncate">
                  <Link to="/p/$slug" params={{ slug: c.project ?? "" }} search={envToSearch(c.env ?? "prod")} className="font-medium hover:underline">{c.project}</Link>
                  <span className="text-muted"> / {c.env} / {c.service}</span>
                </p>
                <ServiceState state={c.state ?? "exited"} />
                <p className="mono text-xs text-muted">{bytes(c.memory ?? 0)} · {(c.cpuPercent ?? 0).toFixed(1)}% CPU</p>
              </li>
            ))}
          </ul>
        )}
      </Panel>
    </>
  );
}

function Health({ ok, name, okText, badText }: { ok: boolean; name: string; okText: string; badText: string }) {
  return (
    <Panel className={cn("flex items-start gap-3 px-3.5 py-3", !ok && "border-danger/50 bg-danger-bg")}>
      {ok ? <CircleCheck className="mt-0.5 size-5 text-live" aria-hidden /> : <CircleX className="mt-0.5 size-5 text-danger" aria-hidden />}
      <div>
        <p className="font-semibold">{name}</p>
        <p className="text-[13px] text-muted">{ok ? okText : badText}</p>
      </div>
    </Panel>
  );
}

function Meter({ title, used, total }: { title: string; used: number; total: number }) {
  const pct = total > 0 ? Math.round((used / total) * 100) : 0;
  const tight = pct >= 85;
  return (
    <Panel className="px-3.5 py-3">
      <div className="flex items-baseline justify-between gap-2">
        <p className="text-xs font-medium text-muted">{title}</p>
        <p className={cn("text-[13px] font-semibold", tight && "text-danger")}>{pct}%{tight && " used, getting full"}</p>
      </div>
      <p className="mt-0.5 text-xl font-semibold">{bytes(used)} <span className="text-[13px] font-normal text-muted">of {bytes(total)}</span></p>
      <div role="meter" aria-label={`${title} used`} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct} className="mt-2 h-2 overflow-hidden rounded-sm bg-subtle">
        <div className={cn("h-full", tight ? "bg-danger" : "bg-ink/70")} style={{ width: `${pct}%` }} />
      </div>
    </Panel>
  );
}
