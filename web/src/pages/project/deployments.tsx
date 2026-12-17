import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { RollbackButton } from "@/components/DeployActions";
import { StatusBadge } from "@/components/status";
import { Button } from "@/components/ui/button";
import { EmptyState, ErrorState, LoadingRows, Panel, Time } from "@/components/ui/misc";
import { duration, firstLine, shortSha } from "@/lib/format";
import { deploymentsQuery } from "@/lib/queries";
import type { Deployment } from "@/lib/types";
import { useProject } from "./context";

const triggers: Record<Deployment["trigger"], string> = {
  push: "Push",
  manual: "Manual",
  config: "Settings change",
  rollback: "Rollback",
  actions: "GitHub Actions",
};

export function DeploymentsTab() {
  const { project, env, envData } = useProject();
  const q = useInfiniteQuery(deploymentsQuery(project.slug, env));

  if (q.isPending) return <LoadingRows rows={5} h="h-[60px]" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const items = q.data.pages.flat();
  if (items.length === 0) {
    return <EmptyState title="No deployments yet">Deploys appear here, newest first, as soon as the first one is queued.</EmptyState>;
  }
  const liveId = envData?.live?.id;

  return (
    <>
      <Panel>
        <ul className="divide-y divide-line">
          {items.map((d) => (
            <li key={d.id} className="grid grid-cols-1 items-center gap-x-4 gap-y-1 px-3.5 py-2.5 sm:grid-cols-[9rem_minmax(0,1fr)_auto]">
              <div>
                <StatusBadge status={d.status} />
                {d.id === liveId && d.status !== "live" && <span className="ml-2 text-xs text-muted">current</span>}
              </div>
              <div className="min-w-0">
                <Link to="/deployments/$id" params={{ id: d.id }} className="block truncate font-medium hover:underline">
                  {firstLine(d.commitMessage) || "No commit message"}
                </Link>
                <p className="truncate text-xs text-muted">
                  <span className="mono">{shortSha(d.commitSha)}</span> · {d.commitAuthor} · {triggers[d.trigger]}
                  {d.rollbackOf ? ` to #${d.rollbackOf}` : ""} · <Time at={d.createdAt} />
                  {d.startedAt && d.finishedAt && ` · ${duration(d.startedAt, d.finishedAt)}`}
                </p>
                {d.status === "failed" && d.error && <p className="mt-0.5 truncate text-xs text-danger">{d.error}</p>}
              </div>
              <div className="flex items-center gap-2 sm:justify-end">
                {d.canRollback && d.id !== liveId && d.status !== "failed" && d.status !== "canceled" && d.status !== "superseded" ? (
                  <RollbackButton slug={project.slug} env={env} deployment={d} />
                ) : d.id !== liveId ? (
                  <span className="text-xs text-muted">{d.status === "replaced" ? "Images removed" : ""}</span>
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      </Panel>
      {q.hasNextPage && (
        <div className="mt-3 flex justify-center">
          <Button pending={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Show older deployments</Button>
        </div>
      )}
    </>
  );
}
