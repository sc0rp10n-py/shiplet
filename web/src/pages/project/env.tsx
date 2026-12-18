import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { Eye, EyeOff, Pencil, Trash2 } from "lucide-react";
import { useEffect, useState } from "react";
import { DataTable, SortableHeader } from "@/components/DataTable";
import { EnvPaste, type EnvEntry } from "@/components/EnvPaste";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { CheckRow, Textarea } from "@/components/ui/form";
import { Badge, CopyButton, EmptyState, ErrorState, Notice, Panel, PanelHead, Time } from "@/components/ui/misc";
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
          <ValueCell key={`${row.original.id}-${row.original.updatedAt}`} base={base} v={row.original} />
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
          <span className="flex justify-end gap-0.5">
            <EditValue base={base} v={v} envLabel={envLabel} onSave={(entry) => save.mutateAsync({ serviceId: v.serviceId, vars: [entry] })} />
            <Confirm
              trigger={<Button size="icon-sm" variant="ghost" aria-label={`Remove ${v.key}`}><Trash2 aria-hidden /></Button>}
              title={`Remove ${v.key}?`}
              description={<>It is removed from {envLabel} on the next deploy. The app may fail to start without it.</>}
              confirmLabel="Remove"
              danger
              onConfirm={() => remove.mutateAsync(v.id)}
            />
          </span>
        );
      },
      meta: { className: "w-24 text-right" },
    },
  ];

  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        These values are for {envLabel} only. They are stored encrypted and take effect on the next deploy. Values stay hidden until you choose to show one.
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

/** How long a shown value stays on screen. */
const SHOW_MS = 30_000;

/** A value is hidden until asked for, shown for a short while, and never kept in the page's data. */
function ValueCell({ base, v }: { base: string; v: EnvVar }) {
  const [value, setValue] = useState<string | null>(null);
  const reveal = useMutation({
    mutationFn: () => api.post<{ value: string }>(`${base}/vars/${v.id}/reveal`),
    onSuccess: (r) => setValue(r.value),
  });
  useEffect(() => {
    if (value === null) return;
    const t = setTimeout(() => setValue(null), SHOW_MS);
    return () => clearTimeout(t);
  }, [value]);

  if (value === null) {
    return (
      <span className="flex items-center gap-1.5">
        <span className="mono text-xs text-muted-foreground">••••••••<span className="sr-only"> has a value</span></span>
        <Button size="icon-xs" variant="ghost" aria-label={`Show the value of ${v.key}`} title="Show value" disabled={reveal.isPending} onClick={() => reveal.mutate()}>
          <Eye aria-hidden />
        </Button>
      </span>
    );
  }
  return (
    <span className="flex items-start gap-1.5">
      <span className="mono min-w-0 max-w-md whitespace-pre-wrap break-all text-xs" data-testid="revealed-value">{value}</span>
      <Button size="icon-xs" variant="ghost" aria-label={`Hide the value of ${v.key}`} title="Hide value" onClick={() => setValue(null)}>
        <EyeOff aria-hidden />
      </Button>
      <CopyButton text={value} label="Copy" className="h-6 px-2 text-xs" />
    </span>
  );
}

/** Change one value. The current value is read when the dialog opens, so it can be edited instead of retyped. */
function EditValue({ base, v, envLabel, onSave }: { base: string; v: EnvVar; envLabel: string; onSave: (entry: EnvEntry) => Promise<unknown> }) {
  const [value, setValue] = useState<string | null>(null);
  const [build, setBuild] = useState(v.buildTime);
  const load = useMutation({
    mutationFn: () => api.post<{ value: string }>(`${base}/vars/${v.id}/reveal`),
    onSuccess: (r) => setValue(r.value),
  });
  return (
    <Confirm
      trigger={<Button size="icon-sm" variant="ghost" aria-label={`Edit ${v.key}`} title="Edit value"><Pencil aria-hidden /></Button>}
      title={`Edit ${v.key}`}
      description={<>Replaces the value in {envLabel}. It takes effect on the next deploy.</>}
      confirmLabel="Save"
      canConfirm={value !== null}
      onOpenChange={(open) => {
        setValue(null);
        if (open) {
          setBuild(v.buildTime);
          load.mutate();
        }
      }}
      onConfirm={() => onSave({ key: v.key, value: value ?? "", buildTime: build })}
    >
      <Textarea
        aria-label={`Value of ${v.key}`}
        value={value ?? ""}
        placeholder={load.isError ? "The current value could not be read." : "Loading the current value…"}
        disabled={value === null}
        onChange={(e) => setValue(e.target.value)}
        className="mono min-h-24 text-xs"
        spellCheck={false}
        autoCapitalize="none"
        autoComplete="off"
      />
      <CheckRow label="Available at build" hint="Also given to the build, so it can end up in the built files." checked={build} onChange={setBuild} />
      <p className="text-xs text-muted-foreground">If a repository .env file changes this name in a later push, that value replaces this one.</p>
    </Confirm>
  );
}
