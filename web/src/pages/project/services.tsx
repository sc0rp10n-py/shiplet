import { useMutation } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { blankService, ServiceForm } from "@/components/ServiceForm";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Badge, Notice, Panel, PanelHead } from "@/components/ui/misc";
import { api, ApiError } from "@/lib/api";
import { envToSearch } from "@/lib/env";
import { cleanService, frameworkLabel, typeShort } from "@/lib/labels";
import { queryClient } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { Service, ServiceInput } from "@/lib/types";
import { useProject } from "./context";

const slugBase = (slug: string) => `/projects/${encodeURIComponent(slug)}/services`;

export function ServicesTab() {
  const { project, envData } = useProject();
  const [adding, setAdding] = useState(false);
  const refresh = () => void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });

  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        Services belong to the whole project, so changes here apply to production and dev. They take effect on the next deploy.
        {project.composeFile && <> This project uses <span className="mono">{project.composeFile}</span>.</>}
      </Notice>
      {envData?.pendingChanges && <Notice tone="warn" title="Redeploy to apply">Some changes are saved but not running yet.</Notice>}
      {project.services.map((s) => (
        <ServiceCard key={s.id} service={s} onChanged={refresh} />
      ))}
      {adding ? (
        <NewService onDone={() => { setAdding(false); refresh(); }} onCancel={() => setAdding(false)} />
      ) : (
        <Button variant="outline" className="self-start" onClick={() => setAdding(true)}><Plus aria-hidden /> Add a service</Button>
      )}
    </div>
  );
}

function ServiceCard({ service, onChanged }: { service: Service; onChanged: () => void }) {
  const { project, env } = useProject();
  const toInput = (s: Service): ServiceInput => {
    // eslint-disable-next-line @typescript-eslint/no-unused-vars
    const { id, projectId, ...rest } = s;
    return rest;
  };
  const [draft, setDraft] = useState<ServiceInput>(() => toInput(service));
  const [open, setOpen] = useState(false);
  const dirty = JSON.stringify(cleanService(draft)) !== JSON.stringify(cleanService(toInput(service)));

  const save = useMutation({
    mutationFn: () => api.put<Service>(`${slugBase(project.slug)}/${service.id}`, cleanService(draft)),
    meta: { inline: true },
    onSuccess: () => {
      onChanged();
      toast(`${draft.name} saved. Redeploy to apply.`);
    },
  });
  const remove = useMutation({
    mutationFn: () => api.del(`${slugBase(project.slug)}/${service.id}`),
    onSuccess: () => {
      onChanged();
      toast(`${service.name} removed.`);
    },
  });
  const errors = save.error instanceof ApiError ? save.error.fields : {};

  return (
    <Panel>
      <PanelHead
        title={
          <span className="flex flex-wrap items-center gap-2">
            {service.name} <Badge>{typeShort[service.type]}</Badge>
            <span className="text-xs font-normal text-muted-foreground">{frameworkLabel[service.framework]}</span>
          </span>
        }
      >
        <Link to="/p/$slug/services/$serviceId" params={{ slug: project.slug, serviceId: service.id }} search={envToSearch(env)} className="text-[13px] text-link hover:underline">
          {service.type === "job" ? "Runs" : "Logs"}
        </Link>
        <Button size="sm" variant="outline" aria-expanded={open} onClick={() => setOpen((o) => !o)}>{open ? "Close" : "Edit"}</Button>
      </PanelHead>
      {open && (
        <div className="flex flex-col gap-3 p-3.5">
          <ServiceForm value={draft} onChange={setDraft} errors={errors} idPrefix={`s${service.id}`} />
          {save.error && !Object.keys(errors).length && <Notice tone="danger">{save.error.message}</Notice>}
          <div className="flex flex-wrap items-center gap-2">
            <Button pending={save.isPending} disabled={!dirty || !draft.name} onClick={() => save.mutate()}>Save changes</Button>
            <Button variant="outline" disabled={!dirty} onClick={() => { setDraft(toInput(service)); save.reset(); }}>Discard</Button>
            <span className="flex-1" />
            {project.services.length > 1 && (
              <Confirm
                trigger={<Button variant="destructive-outline"><Trash2 aria-hidden /> Remove service</Button>}
                title={`Remove ${service.name}?`}
                description="It stops running at the next deploy."
                confirmLabel="Remove service"
                danger
                onConfirm={() => remove.mutateAsync()}
              />
            )}
          </div>
        </div>
      )}
    </Panel>
  );
}

function NewService({ onDone, onCancel }: { onDone: () => void; onCancel: () => void }) {
  const { project } = useProject();
  const [draft, setDraft] = useState<ServiceInput>(() => blankService());
  const create = useMutation({
    mutationFn: () => api.post<Service>(slugBase(project.slug), cleanService(draft)),
    meta: { inline: true },
    onSuccess: () => {
      toast(`${draft.name} added. Redeploy to apply.`);
      onDone();
    },
  });
  const errors = create.error instanceof ApiError ? create.error.fields : {};
  return (
    <Panel>
      <PanelHead title="New service" />
      <div className="flex flex-col gap-3 p-3.5">
        <ServiceForm value={draft} onChange={setDraft} errors={errors} idPrefix="new" />
        {create.error && !Object.keys(errors).length && <Notice tone="danger">{create.error.message}</Notice>}
        <div className="flex gap-2">
          <Button pending={create.isPending} disabled={!draft.name} onClick={() => create.mutate()}>Add service</Button>
          <Button variant="outline" onClick={onCancel}>Cancel</Button>
        </div>
      </div>
    </Panel>
  );
}
