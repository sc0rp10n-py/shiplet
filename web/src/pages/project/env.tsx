import { useMutation, useQuery } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { EnvPaste, type EnvEntry } from "@/components/EnvPaste";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Badge, EmptyState, ErrorState, LoadingRows, Notice, Panel, PanelHead, Time } from "@/components/ui/misc";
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

  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        These values are for {envLabel} only. They are stored encrypted, shown here by name only, and take effect on the next deploy.
      </Notice>
      <Panel>
        <PanelHead title={`Add or replace values in ${envLabel}`} />
        <div className="p-3.5">
          <EnvPaste targets={targets} onAdd={(t, vars) => save.mutateAsync({ serviceId: Number(t), vars })} disabled={save.isPending} />
        </div>
      </Panel>

      <Panel>
        <PanelHead title="Current values">{q.data && <span className="text-xs text-muted">{q.data.length} set</span>}</PanelHead>
        {q.isPending ? (
          <div className="p-3"><LoadingRows rows={3} h="h-9" /></div>
        ) : q.isError ? (
          <div className="p-3"><ErrorState error={q.error} onRetry={() => void q.refetch()} /></div>
        ) : q.data.length === 0 ? (
          <div className="p-3"><EmptyState title={`No values in ${envLabel}`}>Paste a .env file above if the app needs any.</EmptyState></div>
        ) : (
          <ul className="divide-y divide-line">
            {q.data.map((v) => (
              <li key={v.id} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 px-3.5 py-2 text-[13px] sm:grid-cols-[minmax(0,1.4fr)_6rem_minmax(0,1.4fr)_6.5rem_2rem]">
                <span className="mono min-w-0 truncate font-medium">{v.key}</span>
                <span className="order-3 text-muted sm:order-none">{scopeName(v)}</span>
                <span className="order-4 col-span-2 flex flex-wrap gap-1.5 empty:hidden sm:order-none sm:col-span-1">
                  {v.buildTime && <Badge>Available at build</Badge>}
                  {v.public && <Badge tone="warn">Visible to visitors</Badge>}
                </span>
                <span className="order-5 col-span-2 text-xs text-muted sm:order-none sm:col-span-1">Set <Time at={v.updatedAt} /></span>
                <Confirm
                  trigger={<Button size="icon" variant="ghost" aria-label={`Remove ${v.key}`}><Trash2 aria-hidden /></Button>}
                  title={`Remove ${v.key}?`}
                  description={<>It is removed from {envLabel} on the next deploy. The app may fail to start without it.</>}
                  confirmLabel="Remove"
                  danger
                  onConfirm={() => remove.mutateAsync(v.id)}
                />
              </li>
            ))}
          </ul>
        )}
      </Panel>
    </div>
  );
}
