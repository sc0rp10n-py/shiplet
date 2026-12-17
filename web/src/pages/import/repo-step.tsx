import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import type { ColumnDef } from "@tanstack/react-table";
import { RefreshCw } from "lucide-react";
import { useMemo, useState } from "react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { Button } from "@/components/ui/button";
import { CheckRow } from "@/components/ui/form";
import { Badge, EmptyState, ErrorState, ExternalLink, LoadingRows, Time } from "@/components/ui/misc";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { api } from "@/lib/api";
import { queryClient, reposQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { Repo } from "@/lib/types";

export function RepoStep({ selected, onSelect }: { selected: Repo | null; onSelect: (r: Repo) => void }) {
  const q = useQuery(reposQuery);
  const [archived, setArchived] = useState(false);
  const [syncStarting, setSyncStarting] = useState(false);
  const repos = q.data?.repos;

  const columns = useMemo<ColumnDef<Repo>[]>(() => [
    {
      id: "select",
      header: () => <span className="sr-only">Choose</span>,
      enableSorting: false,
      meta: { className: "w-10" },
      cell: ({ row }) => <RadioGroupItem value={String(row.original.id)} aria-label={`Choose ${row.original.fullName}`} />,
    },
    {
      id: "name",
      accessorFn: (r) => r.fullName,
      header: ({ column }) => <SortableHeader column={column} title="Repository" />,
      cell: ({ row }) => {
        const r = row.original;
        return (
          <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <span className="font-medium">{r.fullName}</span>
            {r.private && <Badge>Private</Badge>}
            {r.archived && <Badge tone="warn">Archived</Badge>}
          </span>
        );
      },
    },
    {
      id: "imported",
      header: "Projects",
      enableSorting: false,
      accessorFn: (r) => r.projects.join(" "),
      cell: ({ row }) => (row.original.projects.length > 0 ? <Badge tone="info">Imported as {row.original.projects.join(", ")}</Badge> : null),
    },
    {
      id: "pushed",
      accessorFn: (r) => r.pushedAt,
      header: ({ column }) => <SortableHeader column={column} title="Last push" />,
      cell: ({ row }) => <span className="text-muted-foreground"><Time at={row.original.pushedAt} /></span>,
      meta: { className: "w-32" },
    },
  ], []);

  const sync = async () => {
    setSyncStarting(true);
    try {
      await api.post("/repos/sync");
      await queryClient.invalidateQueries({ queryKey: ["repos"] });
    } catch {
      toast("Could not start the sync.", "error");
    } finally {
      setSyncStarting(false);
    }
  };

  if (q.isPending) return <LoadingRows rows={5} h="h-12" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const { syncing, installUrl } = q.data;
  const list = (repos ?? []).filter((r) => archived || !r.archived);
  const hiddenArchived = (repos ?? []).filter((r) => r.archived).length;
  const busy = syncing || syncStarting;

  if (!repos || repos.length === 0) {
    return (
      <EmptyState
        title="Shiplet cannot see any repositories"
        action={<div className="flex gap-2"><a href={installUrl} className="text-link underline underline-offset-2">Give access on GitHub</a><Button variant="outline" size="sm" onClick={() => void sync()} pending={busy}>Sync</Button></div>}
      >
        Choose which repositories the app may read, then come back and sync.
      </EmptyState>
    );
  }

  return (
    <div className="flex flex-col gap-3">
      <RadioGroup
        value={selected ? String(selected.id) : ""}
        onValueChange={(v) => {
          const r = repos.find((x) => String(x.id) === v);
          if (r) onSelect(r);
        }}
        aria-label="Repositories"
        className="block"
      >
        <DataTable
          label="Repositories"
          columns={columns}
          data={list}
          getRowId={(r) => String(r.id)}
          searchPlaceholder="Search repositories"
          pageSize={10}
          initialSorting={[{ id: "pushed", desc: true }]}
          onRowClick={onSelect}
          empty={<EmptyState title="No repositories match">Only archived repositories are left. Show them with the box below.</EmptyState>}
          toolbar={
            <Button variant="outline" size="sm" onClick={() => void sync()} pending={busy} aria-label="Sync repositories from GitHub">
              {!busy && <RefreshCw aria-hidden />}
              {busy ? "Syncing" : "Sync"}
            </Button>
          }
        />
      </RadioGroup>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <CheckRow label={`Show archived${hiddenArchived ? ` (${hiddenArchived})` : ""}`} checked={archived} onChange={setArchived} />
        <p className="text-sm text-muted-foreground">
          Missing one? <ExternalLink href={installUrl}>Change access on GitHub</ExternalLink>, then sync.
        </p>
      </div>
      {selected && selected.projects.length > 0 && (
        <p className="text-sm text-muted-foreground">
          This repository is already a project (
          {selected.projects.map((s, i) => (
            <span key={s}>{i > 0 && ", "}<Link to="/p/$slug" params={{ slug: s }} className="text-link underline">{s}</Link></span>
          ))}
          ). You can import it again as a separate project.
        </p>
      )}
    </div>
  );
}
