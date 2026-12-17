import { useInfiniteQuery } from "@tanstack/react-query";
import { Link, useNavigate } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { RollbackButton } from "@/components/DeployActions";
import { StatusBadge } from "@/components/status";
import { Button } from "@/components/ui/button";
import { EmptyState, ErrorState, Time } from "@/components/ui/misc";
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

/** Who started it: the dashboard user if there is one, the commit author for pushes, otherwise nobody we know. */
const startedBy = (d: Deployment) => d.triggeredBy || (d.trigger === "push" || d.trigger === "actions" ? d.commitAuthor : "") || "";

export function DeploymentsTab() {
  const { project, env, envData } = useProject();
  const navigate = useNavigate();
  const q = useInfiniteQuery(deploymentsQuery(project.slug, env));
  const liveId = envData?.live?.id;

  const columns: ColumnDef<Deployment>[] = [
    {
      id: "status",
      accessorFn: (d) => d.status,
      header: ({ column }) => <SortableHeader column={column} title="Status" />,
      cell: ({ row }) => {
        const d = row.original;
        return (
          <div>
            <StatusBadge status={d.status} />
            {d.id === liveId && d.status !== "live" && <span className="ml-2 text-xs text-muted-foreground">current</span>}
          </div>
        );
      },
      meta: { className: "w-40" },
    },
    {
      id: "commit",
      accessorFn: (d) => `${d.commitSha} ${d.commitMessage}`,
      header: "Commit",
      enableSorting: false,
      cell: ({ row }) => {
        const d = row.original;
        return (
          <div className="min-w-0">
            <Link to="/deployments/$id" params={{ id: d.id }} className="block max-w-96 truncate font-medium hover:underline">
              {firstLine(d.commitMessage) || "No commit message"}
            </Link>
            <p className="mono text-xs text-muted-foreground">{shortSha(d.commitSha)}</p>
            {d.status === "failed" && d.error && <p className="mt-0.5 max-w-96 truncate text-xs text-destructive">{d.error}</p>}
          </div>
        );
      },
    },
    {
      id: "trigger",
      accessorFn: (d) => triggers[d.trigger],
      header: ({ column }) => <SortableHeader column={column} title="Trigger" />,
      cell: ({ row }) => {
        const d = row.original;
        return (
          <span className="whitespace-nowrap text-muted-foreground">
            {triggers[d.trigger]}
            {d.rollbackOf ? ` to #${d.rollbackOf}` : ""}
          </span>
        );
      },
    },
    {
      id: "by",
      accessorFn: startedBy,
      header: ({ column }) => <SortableHeader column={column} title="By" />,
      cell: ({ getValue }) => <span className="whitespace-nowrap">{getValue<string>() || <span className="text-muted-foreground">—</span>}</span>,
    },
    {
      id: "started",
      accessorFn: (d) => d.createdAt,
      header: ({ column }) => <SortableHeader column={column} title="Started" />,
      cell: ({ row }) => {
        const d = row.original;
        return (
          <div className="whitespace-nowrap">
            <Time at={d.createdAt} />
            {d.startedAt && d.finishedAt && <p className="mono text-xs text-muted-foreground">{duration(d.startedAt, d.finishedAt)}</p>}
          </div>
        );
      },
    },
    {
      id: "actions",
      header: () => <span className="sr-only">Actions</span>,
      enableSorting: false,
      cell: ({ row }) => {
        const d = row.original;
        if (d.canRollback && d.id !== liveId && d.status !== "failed" && d.status !== "canceled" && d.status !== "superseded") {
          return <RollbackButton slug={project.slug} env={env} deployment={d} />;
        }
        return d.id !== liveId && d.status === "replaced" ? <span className="text-xs text-muted-foreground">Images removed</span> : null;
      },
      meta: { className: "w-28 text-right" },
    },
  ];

  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const items = q.data?.pages.flat() ?? [];

  return (
    <>
      <DataTable
        label="Deployments"
        columns={columns}
        data={items}
        loading={q.isPending}
        searchPlaceholder="Search deployments"
        pageSize={50}
        getRowId={(d) => String(d.id)}
        onRowClick={(d) => void navigate({ to: "/deployments/$id", params: { id: d.id } })}
        empty={<EmptyState title="No deployments yet">Deploys appear here, newest first, as soon as the first one is queued.</EmptyState>}
      />
      {q.hasNextPage && (
        <div className="mt-3 flex justify-center">
          <Button variant="outline" pending={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Show older deployments</Button>
        </div>
      )}
    </>
  );
}
