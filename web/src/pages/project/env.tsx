import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { Trash2 } from "lucide-react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { EnvPaste, type EnvEntry } from "@/components/EnvPaste";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Badge, EmptyState, ErrorState, Notice, Panel, PanelHead, Time } from "@/components/ui/misc";
import { api } from "@/lib/api";
import { envPath, queryClient, varsQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { EnvVar } from "@/lib/types";
import { useProject } from "./context";

export function EnvTab() {
  const { project, env } = useProject();
  const q = useQuery(varsQuery(project.slug, env));
  const base = envPath(project.slug, env);
  const refresh = () => {
    void queryClient.invalidateQueries({ queryKey: ["vars", project.slug, env] });
    void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });
  };

  const save = useMutation({
    mutationFn: ({ serviceId, vars }: { serviceId: number; vars: EnvEntry[] }) => api.put<EnvVar[]>(`${base}/vars`, { serviceId, vars }),
    onSuccess: (_d, v) => {
      refresh();
      toast(`Saved ${v.vars.length} ${v.vars.length === 1 ? "value" : "values"}. Redeploy to apply.`);
    },
  });
  const remove = useMutation({
    mutationFn: (id: number) => api.del(`${base}/vars/${id}`),
    onSuccess: () => {
      refresh();
      toast("Removed. Redeploy to apply.");
    },
  });

  const scopeName = (v: EnvVar) => (v.serviceId === 0 ? "Shared" : (project.services.find((s) => s.id === v.serviceId)?.name ?? `Service ${v.serviceId}`));
  const targets = [{ value: "0", label: "Shared by all services" }, ...project.services.map((s) => ({ value: String(s.id), label: s.name }))];
  const envLabel = env === "prod" ? "production" : "dev";
  const emptyVars = (q.data ?? []).filter((v) => v.empty);
  const emptyCount = emptyVars.length;
  const emptyNames = emptyVars.slice(0, 6).map((v) => v.key).join(", ") + (emptyCount > 6 ? ` and ${emptyCount - 6} more` : "");

  const columns: ColumnDef<EnvVar>[] = [
    {
      accessorKey: "key",
      header: ({ column }) => <SortableHeader column={column} title="Name" />,
      cell: ({ row }) => <span className="mono font-medium">{row.original.key}</span>,
    },
    {
      id: "scope",
      accessorFn: scopeName,
      header: ({ column }) => <SortableHeader column={column} title="Used by" />,
      cell: ({ getValue }) => <span className="text-muted-foreground">{getValue<string>()}</span>,
    },
    {
      id: "value",
      header: "Value",
      enableSorting: false,
      accessorFn: (v) => (v.empty ? "empty" : "set"),
      cell: ({ row }) =>
        row.original.empty ? (
          <span title="The stored value is empty. Most apps read this as not set."><Badge tone="warn">Empty</Badge></span>
        ) : (
          <span className="mono text-xs text-muted-foreground" title="Has a value. It is stored encrypted and cannot be read back.">
            ••••••••<span className="sr-only"> has a value</span>
          </span>
        ),
    },
    {
      id: "flags",
      header: "Visibility",
      enableSorting: false,
      cell: ({ row }) => (
        <span className="flex flex-wrap gap-1.5">
          {row.original.buildTime && <Badge>Available at build</Badge>}
          {row.original.public && <Badge tone="warn">Visible to visitors</Badge>}
        </span>
      ),
    },
    {
      id: "updated",
      accessorFn: (v) => v.updatedAt,
      header: ({ column }) => <SortableHeader column={column} title="Updated" />,
      cell: ({ row }) => <Time at={row.original.updatedAt} className="text-muted-foreground" />,
    },
    {
      id: "actions",
      header: () => <span className="sr-only">Actions</span>,
      enableSorting: false,
      cell: ({ row }) => {
        const v = row.original;
        return (
          <Confirm
            trigger={<Button size="icon-sm" variant="ghost" aria-label={`Remove ${v.key}`}><Trash2 aria-hidden /></Button>}
            title={`Remove ${v.key}?`}
            description={<>It is removed from {envLabel} on the next deploy. The app may fail to start without it.</>}
            confirmLabel="Remove"
            danger
            onConfirm={() => remove.mutateAsync(v.id)}
          />
        );
      },
      meta: { className: "w-12 text-right" },
    },
  ];

  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        These values are for {envLabel} only. They are stored encrypted and take effect on the next deploy. They can not be read back, so the list shows each name and whether it has a value or is empty.
      </Notice>
      <Panel>
        <PanelHead title={`Add or replace values in ${envLabel}`} />
        <div className="p-3.5">
          <EnvPaste targets={targets} onAdd={(t, vars) => save.mutateAsync({ serviceId: Number(t), vars })} disabled={save.isPending} />
        </div>
      </Panel>

      <section aria-labelledby="current-values" className="flex flex-col gap-2">
        <h2 id="current-values" className="text-sm font-semibold">
          Current values {q.data && <span className="ml-1 font-normal text-muted-foreground">{q.data.length - emptyCount} set{emptyCount > 0 && `, ${emptyCount} empty`}</span>}
        </h2>
        {emptyCount > 0 && (
          <Notice tone="warn">
            {emptyCount} {emptyCount === 1 ? "value is" : "values are"} empty: {emptyNames}. Most apps read an empty value as not set. Paste the real values above, then redeploy.
          </Notice>
        )}
        {q.isError ? (
          <ErrorState error={q.error} onRetry={() => void q.refetch()} />
        ) : (
          <DataTable
            label={`Environment variables in ${envLabel}`}
            columns={columns}
            data={q.data ?? []}
            loading={q.isPending}
            searchPlaceholder="Search variables"
            getRowId={(v) => String(v.id)}
            empty={<EmptyState title={`No values in ${envLabel}`}>Paste a .env file above if the app needs any.</EmptyState>}
          />
        )}
      </section>
    </div>
  );
}
