import { useMutation, useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ArrowUpRight, CircleAlert, CircleCheck, Trash2 } from "lucide-react";
import { useEffect, useState, type FormEvent } from "react";
import { DataTable } from "@/components/DataTable";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { Field, Input, Select } from "@/components/ui/form";
import { Badge, EmptyState, Notice, Panel, PanelHead } from "@/components/ui/misc";
import { api, ApiError } from "@/lib/api";
import { routeUrl } from "@/lib/env";
import { envPath, queryClient } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { Environment, Route } from "@/lib/types";
import { useProject } from "./context";

const HOST = /^(?!-)([a-z0-9-]{1,63}\.)+[a-z]{2,}$/i;

export function DomainsTab() {
  const { project, env, envData } = useProject();
  const base = envPath(project.slug, env);
  const refresh = () => void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });
  const remove = useMutation({
    mutationFn: (id: number) => api.del(`${base}/routes/${id}`),
    onSuccess: () => {
      refresh();
      toast("Domain removed.");
    },
  });
  const routes = envData?.routes ?? [];

  const columns: ColumnDef<Route>[] = [
    {
      id: "address",
      accessorFn: (r) => `${r.host}${r.path && r.path !== "/" ? r.path : ""}`,
      header: "Address",
      cell: ({ row }) => {
        const r = row.original;
        return (
          <a href={routeUrl(r)} target="_blank" rel="noreferrer noopener" className="inline-flex max-w-80 items-center gap-0.5 text-link hover:underline">
            <span className="truncate">{r.host}{r.path && r.path !== "/" ? r.path : ""}</span>
            <ArrowUpRight className="size-3.5 shrink-0" aria-hidden />
          </a>
        );
      },
    },
    {
      id: "service",
      accessorFn: (r) => project.services.find((s) => s.id === r.serviceId)?.name ?? "",
      header: "Service",
      cell: ({ getValue }) => <span className="text-muted-foreground">{getValue<string>()}</span>,
    },
    {
      id: "kind",
      accessorFn: (r) => (r.custom ? "Custom domain" : "Automatic"),
      header: "Type",
      cell: ({ row }) => (row.original.custom ? <Badge>Custom domain</Badge> : <span className="text-xs text-muted-foreground">Automatic</span>),
    },
    {
      id: "actions",
      header: () => <span className="sr-only">Actions</span>,
      cell: ({ row }) => {
        const r = row.original;
        return r.custom ? (
          <Confirm
            trigger={<Button size="icon-sm" variant="ghost" aria-label={`Remove ${r.host}`}><Trash2 aria-hidden /></Button>}
            title={`Remove ${r.host}?`}
            description="Visitors to this domain get an error right away. The automatic address keeps working."
            confirmLabel="Remove domain"
            danger
            onConfirm={() => remove.mutateAsync(r.id)}
          />
        ) : null;
      },
      meta: { className: "w-12 text-right" },
    },
  ];

  return (
    <div className="flex flex-col gap-4">
      <section aria-labelledby="addresses-h" className="flex flex-col gap-2">
        <h2 id="addresses-h" className="text-sm font-semibold">Addresses</h2>
        <DataTable
          label="Addresses"
          columns={columns}
          data={routes}
          getRowId={(r) => String(r.id)}
          empty={<EmptyState title="No addresses yet">Routes are created on the first deploy. You can add your own domain below.</EmptyState>}
        />
      </section>
      <AddDomain onAdded={refresh} />
      {env === "dev" && envData && <DevPassword envData={envData} />}
    </div>
  );
}

function AddDomain({ onAdded }: { onAdded: () => void }) {
  const { project, env } = useProject();
  const webs = project.services.filter((s) => s.type === "web");
  const [host, setHost] = useState("");
  const [serviceId, setServiceId] = useState(String(webs[0]?.id ?? ""));
  const [path, setPath] = useState("");
  const h = host.trim().toLowerCase();
  const valid = HOST.test(h);

  // Check DNS once the name looks complete, after a short pause.
  const [checked, setChecked] = useState("");
  useEffect(() => {
    if (!valid) return;
    const t = setTimeout(() => setChecked(h), 600);
    return () => clearTimeout(t);
  }, [h, valid]);
  const dns = useQuery({
    queryKey: ["dns", checked],
    queryFn: () => api.get<{ ok: boolean; expected: string[]; found: string[]; proxied: boolean }>(`/dns-check?host=${encodeURIComponent(checked)}`),
    enabled: valid && checked === h,
    staleTime: 0,
    retry: false,
  });

  const add = useMutation({
    mutationFn: () => api.post(`${envPath(project.slug, env)}/routes`, { serviceId: Number(serviceId), host: h, ...(path.trim() ? { path: path.trim() } : {}) }),
    meta: { inline: true },
    onSuccess: () => {
      onAdded();
      toast(`${h} added.`);
      setHost("");
      setPath("");
      setChecked("");
    },
  });
  const fields = add.error instanceof ApiError ? add.error.fields : {};
  const submit = (e: FormEvent) => {
    e.preventDefault();
    add.mutate();
  };

  return (
    <Panel>
      <PanelHead title="Add your own domain" />
      <form onSubmit={submit} className="flex flex-col gap-3 p-3.5">
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)_minmax(0,1fr)]">
          <Field label="Domain" error={fields.host} hint="For example app.example.com">
            {(p) => <Input {...p} value={host} onChange={(e) => setHost(e.target.value)} autoCapitalize="none" spellCheck={false} placeholder="app.example.com" />}
          </Field>
          <Field label="Service" error={fields.serviceId}>
            {(p) => (
              <Select {...p} value={serviceId} onChange={(e) => setServiceId(e.target.value)}>
                {webs.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
              </Select>
            )}
          </Field>
          <Field label="Path (optional)" error={fields.path} hint="Leave empty for the whole domain">
            {(p) => <Input {...p} value={path} onChange={(e) => setPath(e.target.value)} placeholder="/api" className="mono" />}
          </Field>
        </div>
        <DnsResult loading={valid && dns.isFetching} data={dns.data} host={h} shown={valid && checked === h} failed={dns.isError} />
        {add.error && !Object.keys(fields).length && <Notice tone="danger">{add.error.message}</Notice>}
        <Button type="submit" className="self-start" pending={add.isPending} disabled={!valid || !serviceId}>Add domain</Button>
      </form>
    </Panel>
  );
}

function DnsResult({ loading, data, host, shown, failed }: { loading: boolean; data?: { ok: boolean; expected: string[]; found: string[]; proxied: boolean }; host: string; shown: boolean; failed: boolean }) {
  return (
    <div aria-live="polite" className="min-h-5 text-[13px]">
      {loading && <p className="text-muted-foreground">Checking DNS for {host}</p>}
      {shown && !loading && failed && <p className="text-muted-foreground">Could not check DNS. You can still add the domain.</p>}
      {shown && !loading && data && data.ok && (
        <p className="flex items-center gap-1.5 text-live"><CircleCheck className="size-4" aria-hidden />{host} points at this server.</p>
      )}
      {shown && !loading && data && !data.ok && data.proxied && (
        <p className="flex items-start gap-1.5 text-info"><CircleCheck className="mt-0.5 size-4 shrink-0" aria-hidden />{host} points at Cloudflare, so Shiplet cannot see the server address behind it. This is fine when the proxy is on.</p>
      )}
      {shown && !loading && data && !data.ok && !data.proxied && (
        <div className="text-warn">
          <p className="flex items-center gap-1.5"><CircleAlert className="size-4" aria-hidden />{host} does not point at this server yet.</p>
          <p className="mt-1 text-muted-foreground">
            Add an A record to <span className="mono text-foreground">{data.expected.join(", ") || "the server address"}</span>.
            {data.found.length > 0 ? <> It now points to <span className="mono">{data.found.join(", ")}</span>.</> : " No record was found."} DNS changes can take a few minutes.
          </p>
        </div>
      )}
    </div>
  );
}

function DevPassword({ envData }: { envData: Environment }) {
  const { project, env } = useProject();
  const [user, setUser] = useState(envData.authUser || "dev");
  const [pw, setPw] = useState("");
  const base = envPath(project.slug, env);
  const save = useMutation({
    mutationFn: (body: { authUser: string; authPassword?: string }) => api.patch(base, body),
    meta: { inline: true },
    onSuccess: (_d, v) => {
      void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });
      toast(v.authUser ? "Password saved." : "Password turned off.");
      setPw("");
    },
  });
  return (
    <Panel>
      <PanelHead title="Dev password">
        {envData.authUser && (
          <Confirm
            trigger={<Button size="sm" variant="outline">Turn off</Button>}
            title="Turn off the dev password?"
            description="Anyone with the address can open the dev site."
            confirmLabel="Turn off"
            onConfirm={() => save.mutateAsync({ authUser: "" })}
          />
        )}
      </PanelHead>
      <form
        className="flex flex-col gap-3 p-3.5"
        onSubmit={(e) => {
          e.preventDefault();
          save.mutate({ authUser: user.trim(), authPassword: pw });
        }}
      >
        <p className="text-[13px] text-muted-foreground">
          {envData.authUser ? <>Visitors need the password for <span className="mono">{envData.authUser}</span>. Enter a new one to change it.</> : "Ask visitors for a name and password before they see the dev site."}
        </p>
        <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
          <Field label="User name">{(p) => <Input {...p} value={user} onChange={(e) => setUser(e.target.value)} autoComplete="off" />}</Field>
          <Field label="Password">{(p) => <Input {...p} type="password" value={pw} onChange={(e) => setPw(e.target.value)} autoComplete="new-password" />}</Field>
        </div>
        {save.error && <Notice tone="danger">{save.error.message}</Notice>}
        <Button type="submit" className="self-start" pending={save.isPending} disabled={!user.trim() || !pw}>
          {envData.authUser ? "Change password" : "Turn on password"}
        </Button>
      </form>
    </Panel>
  );
}

