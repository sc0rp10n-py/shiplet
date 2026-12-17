import { useMutation, useQuery } from "@tanstack/react-query";
import { getRouteApi, Link } from "@tanstack/react-router";
import { CircleCheck, CircleX, LoaderCircle, Play } from "lucide-react";
import { useState } from "react";
import { LogViewer } from "@/components/LogViewer";
import { EnvTag } from "@/components/status";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Badge, EmptyState, ErrorState, LoadingRows, Notice, Panel, PanelHead, Time } from "@/components/ui/misc";
import { useLogStream } from "@/hooks/useLogStream";
import { parseAnsi } from "@/lib/ansi";
import { api } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { duration } from "@/lib/format";
import { typeShort } from "@/lib/labels";
import { envPath, queryClient, runsQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { JobRun } from "@/lib/types";
import { useProject } from "./context";

const route = getRouteApi("/p/$slug/services/$serviceId");

export function ServiceDetail() {
  const { serviceId } = route.useParams();
  const { project, env, envData } = useProject();
  const service = project.services.find((s) => s.id === serviceId);
  if (!service) {
    return <Notice tone="warn" title="Service not found">It may have been removed. <Link to="/p/$slug/services" params={{ slug: project.slug }} search={envToSearch(env)} className="underline">Back to services</Link></Notice>;
  }
  return (
    <div className="flex flex-col gap-4">
      <div>
        <p className="text-[13px] text-muted-foreground">
          <Link to="/p/$slug/services" params={{ slug: project.slug }} search={envToSearch(env)} className="hover:text-foreground hover:underline">Services</Link> /
        </p>
        <h2 className="flex flex-wrap items-center gap-2 text-lg font-semibold">
          {service.name} <Badge>{typeShort[service.type]}</Badge> <EnvTag env={env} />
        </h2>
      </div>
      {!envData?.enabled ? (
        <Notice tone="warn" title="This environment is off">Turn it on in Overview to see output from {service.name}.</Notice>
      ) : service.type === "job" ? (
        <Runs serviceId={service.id} schedule={service.schedule} />
      ) : (
        <ServiceLogs serviceId={service.id} />
      )}
    </div>
  );
}

function ServiceLogs({ serviceId }: { serviceId: number }) {
  const { project, env } = useProject();
  const { buffer, state } = useLogStream({ url: `/api${envPath(project.slug, env)}/services/${serviceId}/logs` });
  return (
    <LogViewer
      buffer={buffer}
      state={state}
      label="Service log"
      className="h-[68dvh] min-h-80"
      emptyText="No output yet. The last 200 lines appear here when the service writes something."
    />
  );
}

function Runs({ serviceId, schedule }: { serviceId: number; schedule?: string }) {
  const { project, env } = useProject();
  const q = useQuery({ ...runsQuery(project.slug, env, serviceId), refetchInterval: (query) => (query.state.data?.some((r) => !r.finishedAt) ? 2000 : false) });
  const [open, setOpen] = useState<number | null>(null);
  const run = useMutation({
    mutationFn: () => api.post(`${envPath(project.slug, env)}/services/${serviceId}/runs`),
    onSuccess: () => {
      toast("Job started.");
      void queryClient.invalidateQueries({ queryKey: ["runs", project.slug, env, serviceId] });
    },
  });

  return (
    <Panel>
      <PanelHead title="Runs">
        <span className="hidden text-xs text-muted-foreground sm:inline">{schedule ? <>Schedule <span className="mono">{schedule}</span></> : "No schedule, runs by hand"}</span>
        <Confirm
          trigger={<Button size="sm" pending={run.isPending}><Play aria-hidden /> Run now</Button>}
          title="Run this job now?"
          description={env === "prod" ? "It runs in production with production values, in addition to its normal schedule." : "It runs in dev, in addition to its normal schedule."}
          confirmLabel="Run now"
          onConfirm={() => run.mutateAsync()}
        />
      </PanelHead>
      {q.isPending ? (
        <div className="p-3"><LoadingRows rows={3} h="h-10" /></div>
      ) : q.isError ? (
        <div className="p-3"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div>
      ) : q.data.length === 0 ? (
        <div className="p-3"><EmptyState title="No runs yet">Runs appear here once the schedule fires or you run the job by hand.</EmptyState></div>
      ) : (
        <ul className="divide-y divide-border">
          {q.data.map((r) => (
            <li key={r.id}>
              <div className="flex flex-wrap items-center gap-x-4 gap-y-1 px-3.5 py-2 text-[13px]">
                <span className="w-24"><RunStatus run={r} /></span>
                <span className="w-20 text-muted-foreground">{r.trigger === "manual" ? "By hand" : "Schedule"}</span>
                <span className="flex-1 text-muted-foreground"><Time at={r.startedAt} /> · {duration(r.startedAt, r.finishedAt) || "running"}</span>
                <Button size="sm" variant="outline" aria-expanded={open === r.id} onClick={() => setOpen(open === r.id ? null : r.id)}>{open === r.id ? "Hide output" : "Show output"}</Button>
              </div>
              {open === r.id && <RunOutput run={r} />}
            </li>
          ))}
        </ul>
      )}
    </Panel>
  );
}

function RunStatus({ run }: { run: JobRun }) {
  if (!run.finishedAt) return <span className="inline-flex items-center gap-1.5 font-medium text-info"><LoaderCircle className="spin size-4" aria-hidden />Running</span>;
  if (run.exitCode === 0) return <span className="inline-flex items-center gap-1.5 font-medium text-live"><CircleCheck className="size-4" aria-hidden />Succeeded</span>;
  return <span className="inline-flex items-center gap-1.5 font-medium text-destructive"><CircleX className="size-4" aria-hidden />Failed{run.exitCode != null && ` (${run.exitCode})`}</span>;
}

const MAX_LINES = 1000;
function RunOutput({ run }: { run: JobRun }) {
  const q = useQuery({
    queryKey: ["job-run-log", run.id],
    queryFn: () => api.get<string>(`/job-runs/${run.id}/log`),
    refetchInterval: run.finishedAt ? false : 2000,
  });
  const lines = (q.data ?? "").replace(/\n$/, "").split("\n");
  const shown = lines.slice(-MAX_LINES);
  return (
    <div className="border-t border-border">
      {q.isPending ? (
        <p className="px-3.5 py-2 text-[13px] text-muted-foreground">Loading output</p>
      ) : q.isError ? (
        <div className="p-3"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div>
      ) : (
        <pre className="log max-h-80 overflow-auto py-2" tabIndex={0} aria-label={`Output of run ${run.id}`}>
          {q.data === "" ? <span className="px-3 text-muted-foreground">No output.</span> : null}
          {lines.length > MAX_LINES && <div className="log-line text-[#8b9a9f]">First {lines.length - MAX_LINES} lines hidden</div>}
          {q.data !== "" && shown.map((l, i) => (
            <div key={i} className="log-line">{parseAnsi(l).map((s, j) => (s.cls ? <span key={j} className={s.cls}>{s.text}</span> : s.text))}</div>
          ))}
        </pre>
      )}
    </div>
  );
}
