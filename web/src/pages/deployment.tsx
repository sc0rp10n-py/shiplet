import { useMutation, useQuery } from "@tanstack/react-query";
import { getRouteApi, Link } from "@tanstack/react-router";
import { Ban, Check, CircleX, Circle, LoaderCircle, SkipForward } from "lucide-react";
import { useEffect, useState } from "react";
import { RollbackButton } from "@/components/DeployActions";
import { LogViewer } from "@/components/LogViewer";
import { EnvTag, StatusBadge } from "@/components/status";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Confirm } from "@/components/ui/confirm";
import { Badge, CodeBlock, CopyButton, ErrorState, Notice, Panel, PanelHead, Skeleton, Time } from "@/components/ui/misc";
import { useLogStream } from "@/hooks/useLogStream";
import { api, ApiError } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { duration, firstLine, shortSha } from "@/lib/format";
import { deploymentQuery, projectQuery, queryClient } from "@/lib/queries";
import { toast } from "@/lib/toast";
import { isRunning, type Deployment, type DeployStatus } from "@/lib/types";
import { cn } from "@/lib/utils";

const route = getRouteApi("/deployments/$id");

const STAGES: { key: DeployStatus; label: string }[] = [
  { key: "fetching", label: "Fetching code" },
  { key: "building", label: "Building" },
  { key: "releasing", label: "Releasing" },
  { key: "rolling_out", label: "Rolling out" },
  { key: "live", label: "Live" },
];

type StageState = "done" | "current" | "todo" | "failed" | "stopped" | "skipped";

function stageStates(status: DeployStatus): StageState[] {
  const idx = STAGES.findIndex((s) => s.key === status);
  if (status === "live" || status === "replaced") return STAGES.map(() => "done");
  if (idx >= 0) return STAGES.map((_, i) => (i < idx ? "done" : i === idx ? "current" : "todo"));
  if (status === "queued") return STAGES.map(() => "todo");
  // The contract does not say which step a deploy stopped at, so only the end is marked.
  const end: StageState = status === "failed" ? "failed" : status === "canceled" ? "stopped" : "skipped";
  return STAGES.map((_, i) => (i === STAGES.length - 1 ? end : "todo"));
}

function useSeconds(active: boolean) {
  const [, setN] = useState(0);
  useEffect(() => {
    if (!active) return;
    const t = setInterval(() => setN((n) => n + 1), 1000);
    return () => clearInterval(t);
  }, [active]);
}

export function DeploymentPage() {
  const { id } = route.useParams();
  const q = useQuery(deploymentQuery(id));
  const d = q.data;
  const project = useQuery({ ...projectQuery(d?.projectSlug ?? ""), enabled: !!d?.projectSlug });
  const running = d ? isRunning(d.status) : true;
  useSeconds(!!d && running);

  const { buffer, state } = useLogStream<Deployment>({
    url: `/api/deployments/${id}/log`,
    onDone: () => {
      void queryClient.invalidateQueries({ queryKey: ["deployment", id] });
      void queryClient.invalidateQueries({ queryKey: ["project"] });
      void queryClient.invalidateQueries({ queryKey: ["projects"] });
    },
  });

  const cancel = useMutation({
    mutationFn: () => api.post(`/deployments/${id}/cancel`),
    onSuccess: () => {
      toast("Cancel requested.");
      void queryClient.invalidateQueries({ queryKey: ["deployment", id] });
    },
  });

  if (q.isPending) {
    return (
      <div className="flex flex-col gap-3" role="status" aria-label="Loading">
        <Skeleton className="h-7 w-80" />
        <Skeleton className="h-16 w-full" />
        <Skeleton className="h-96 w-full" />
      </div>
    );
  }
  if (q.isError || !d) {
    return q.error instanceof ApiError && q.error.status === 404 ? (
      <Notice tone="warn" title="Deployment not found">It may belong to a project that was deleted. <Link to="/" className="underline">Back to projects</Link></Notice>
    ) : (
      <ErrorState error={q.error} onRetry={() => void q.refetch()} />
    );
  }

  const slug = d.projectSlug ?? "";
  const env = d.env ?? "prod";
  const envData = project.data?.envs.find((e) => e.name === env);
  const liveNow = envData?.live;
  const previousLive = liveNow && liveNow.id !== d.id ? liveNow : undefined;
  const stages = stageStates(d.status);
  const canRollback = d.canRollback && d.status !== "live" && d.status !== "failed" && d.status !== "canceled" && d.status !== "superseded";

  return (
    <>
      <p className="text-sm text-muted-foreground">
        <Link to="/p/$slug" params={{ slug }} search={envToSearch(env)} className="hover:text-foreground hover:underline">{slug}</Link>
        {" / "}
        <Link to="/p/$slug/deployments" params={{ slug }} search={envToSearch(env)} className="hover:text-foreground hover:underline">Deployments</Link>
      </p>
      <div className="mt-1 mb-4 flex flex-wrap items-start justify-between gap-x-4 gap-y-3">
        <div className="min-w-0">
          <h1 className="text-xl font-semibold leading-tight">{firstLine(d.commitMessage) || "No commit message"}</h1>
          <p className="mt-1.5 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted-foreground">
            <EnvTag env={env} />
            <Badge className="mono">{shortSha(d.commitSha)}</Badge>
            <span>by {d.commitAuthor || "unknown"}</span>
            <span>{triggerText(d)}</span>
            {d.triggeredBy && <span>Started by {d.triggeredBy}</span>}
            <Time at={d.createdAt} />
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {running && (
            <Confirm
              trigger={<Button variant="destructive-outline" pending={cancel.isPending}>Cancel deploy</Button>}
              title="Cancel this deploy?"
              description={
                d.status === "releasing" || d.status === "rolling_out"
                  ? "It is past the build step. Shiplet stops where it can and keeps the current version live, but a release command that already ran is not undone."
                  : "The build stops. The current version stays live."
              }
              confirmLabel="Cancel deploy"
              danger
              onConfirm={() => cancel.mutateAsync()}
            />
          )}
          {canRollback && <RollbackButton slug={slug} env={env} deployment={d} trigger={<Button variant="outline">Roll back to this version</Button>} />}
        </div>
      </div>

      <Card className="mb-4 flex-row flex-wrap items-center gap-x-6 gap-y-2 px-3.5 py-3 shadow-none">
        <div aria-live="polite" className="text-base">
          <StatusBadge status={d.status} className="text-base" />
        </div>
        <ol aria-label="Deploy progress" className="flex flex-1 flex-wrap items-center gap-x-1 gap-y-2">
          {STAGES.map((s, i) => (
            <Stage key={s.key} label={i === STAGES.length - 1 && stages[i] === "failed" ? "Failed" : i === STAGES.length - 1 && stages[i] === "stopped" ? "Canceled" : i === STAGES.length - 1 && stages[i] === "skipped" ? "Skipped" : s.label} state={stages[i]!} last={i === STAGES.length - 1} />
          ))}
        </ol>
        <p className="mono ml-auto text-sm text-muted-foreground">{d.startedAt ? duration(d.startedAt, d.finishedAt) : "waiting to start"}</p>
      </Card>

      <Summary d={d} slug={slug} previousLive={previousLive} />

      <LogViewer buffer={buffer} state={state} label="Deploy log" className="mt-4 h-[60dvh] min-h-80" emptyText={d.status === "queued" ? "Queued. The log starts when the worker picks this up." : "Waiting for output."} />

      <div className="mt-6 grid grid-cols-1 gap-4 lg:grid-cols-2">
        <Panel>
          <PanelHead title="Images" />
          {d.images && d.images.length > 0 ? (
            <ul className="divide-y divide-border">
              {d.images.map((im) => (
                <li key={im.service} className="flex flex-wrap items-baseline justify-between gap-x-3 px-3.5 py-2 text-[13px]">
                  <span className="font-medium">{im.service}</span>
                  <span className="mono text-xs text-muted-foreground">{im.image}{im.reused ? " (reused)" : ""}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="px-3.5 py-3 text-[13px] text-muted-foreground">Images appear after the build.</p>
          )}
        </Panel>
        <Panel>
          <PanelHead title="Final Compose file">{d.compose && <CopyButton text={d.compose} />}</PanelHead>
          <div className="p-3">
            {d.compose ? (
              <>
                <p className="mb-2 text-xs text-muted-foreground">This is what runs. Secret values are hidden.</p>
                <CodeBlock className="max-h-72">{d.compose}</CodeBlock>
              </>
            ) : (
              <p className="text-[13px] text-muted-foreground">The file is written after the code is fetched and checked.</p>
            )}
          </div>
        </Panel>
      </div>
    </>
  );
}

function triggerText(d: Deployment): string {
  switch (d.trigger) {
    case "push": return "Pushed";
    case "manual": return "Started by hand";
    case "config": return "Started after a settings change";
    case "rollback": return d.rollbackOf ? `Rolled back to #${d.rollbackOf}` : "Rollback";
    case "actions": return "Built on GitHub Actions";
  }
}

function Stage({ label, state, last }: { label: string; state: StageState; last: boolean }) {
  const icon = {
    done: <Check className="size-3.5 text-live" strokeWidth={3} aria-hidden />,
    current: <LoaderCircle className="spin size-3.5 text-info" aria-hidden />,
    todo: <Circle className="size-3 text-muted-foreground/50" aria-hidden />,
    failed: <CircleX className="size-3.5 text-destructive" aria-hidden />,
    stopped: <Ban className="size-3.5 text-muted-foreground" aria-hidden />,
    skipped: <SkipForward className="size-3.5 text-muted-foreground" aria-hidden />,
  }[state];
  const spoken = { done: "done", current: "in progress", todo: "not started", failed: "failed", stopped: "canceled", skipped: "skipped" }[state];
  return (
    <li className="flex items-center gap-1 text-[13px]" aria-current={state === "current" ? "step" : undefined}>
      <span className="grid size-5 place-items-center">{icon}</span>
      <span className={cn(state === "current" && "font-semibold", state === "todo" && "text-muted-foreground", state === "failed" && "font-semibold text-destructive")}>{label}</span>
      <span className="sr-only">, {spoken}</span>
      {!last && <span aria-hidden className="mx-1.5 h-px w-4 bg-border" />}
    </li>
  );
}

function Summary({ d, slug, previousLive }: { d: { id: number; status: DeployStatus; error: string; trigger: Deployment["trigger"] }; slug: string; previousLive: Deployment | undefined }) {
  const newer = previousLive && previousLive.id > d.id;
  const prev = previousLive ? (
    newer ? (
      <>A newer version, <span className="mono">{shortSha(previousLive.commitSha)}</span> ({firstLine(previousLive.commitMessage)}), is live now.</>
    ) : (
    <>
      The previous version, <span className="mono">{shortSha(previousLive.commitSha)}</span> ({firstLine(previousLive.commitMessage)}), is still live. Visitors are not affected.
    </>
    )
  ) : (
    <>Nothing was live here before, so nothing is being served yet.</>
  );
  if (d.status === "failed") {
    return (
      <Notice tone="danger" title="This deploy failed">
        {d.error && <p className="mono mt-0.5 whitespace-pre-wrap text-xs">{d.error}</p>}
        <p className="mt-1.5">{prev}</p>
        <p className="mt-1.5 text-muted-foreground">The log below shows the step that failed. Fix it, push again, or <Link to="/p/$slug/deployments" params={{ slug }} className="underline">roll back to an older version</Link>.</p>
      </Notice>
    );
  }
  if (d.status === "canceled") return <Notice tone="warn" title="This deploy was canceled">{prev}</Notice>;
  if (d.status === "superseded") return <Notice tone="info" title="Skipped">A newer commit arrived before this one started, so only the newer one was deployed.</Notice>;
  if (d.status === "replaced") return <Notice tone="info" title="A newer deploy replaced this one">You can roll back to it while its images are still on the server.</Notice>;
  if (d.trigger === "rollback" && d.status === "live") return <Notice tone="info" title="Rolled back">Release commands did not run again.</Notice>;
  if (isRunning(d.status) && d.status !== "queued" && previousLive) return <Notice tone="info">The previous version, <span className="mono">{shortSha(previousLive.commitSha)}</span>, keeps serving visitors until this one passes its health checks.</Notice>;
  return null;
}
