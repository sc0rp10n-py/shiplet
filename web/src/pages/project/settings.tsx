import { useMutation, useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { CheckRow, Field, Input, RadioGroup, RadioItem } from "@/components/ui/form";
import { CodeBlock, CopyButton, ErrorState, ExternalLink, LoadingRows, Panel, PanelHead } from "@/components/ui/misc";
import { api, ApiError } from "@/lib/api";
import { envPath, queryClient, workflowQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { BuildMode, EnvName, Environment } from "@/lib/types";
import { isAdmin, useMe } from "@/lib/access";
import { useProject } from "./context";
import { ServicesSource } from "./services-source";

export function SettingsTab() {
  const admin = isAdmin(useMe());
  return (
    <div className="flex flex-col gap-6">
      <BuildSettings />
      <ServicesSource />
      <Environments />
      {admin && <DangerZone />}
    </div>
  );
}

function BuildSettings() {
  const { project } = useProject();
  const [mode, setMode] = useState<BuildMode>(project.buildMode);
  const changed = mode !== project.buildMode;
  const save = useMutation({
    mutationFn: () => api.patch(`/projects/${encodeURIComponent(project.slug)}`, { buildMode: mode }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });
      toast("Build mode saved.");
    },
  });
  return (
    <Panel>
      <PanelHead title="Where to build" />
      <div className="flex flex-col gap-4 p-3.5">
        <RadioGroup value={mode} onValueChange={(v) => setMode(v as BuildMode)} className="flex flex-col gap-3" aria-label="Build mode">
          <RadioItem value="server" label="On this server" hint="Simple. Every push is built here, one build at a time. Uses the server's memory and disk while it runs." />
          <RadioItem value="actions" label="On GitHub Actions" hint="Builds run on GitHub and the server only pulls the finished images. Better for large builds or a small server." />
        </RadioGroup>
        {changed && (
          <div>
            <Confirm
              trigger={<Button>Save build mode</Button>}
              title="Change where builds run?"
              description={mode === "actions" ? "Pushes stop building on this server. You need to commit the workflow file below, or nothing will deploy." : "Pushes are built on this server again. The workflow file on GitHub stays, but its results are ignored."}
              confirmLabel="Change build mode"
              onConfirm={() => save.mutateAsync()}
            />
          </div>
        )}
        {mode === "actions" && <Workflow slug={project.slug} saved={project.buildMode === "actions"} />}
      </div>
    </Panel>
  );
}

function Workflow({ slug, saved }: { slug: string; saved: boolean }) {
  const q = useQuery(workflowQuery(slug));
  if (q.isPending) return <LoadingRows rows={1} h="h-40" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const w = q.data;
  return (
    <div className="flex flex-col gap-2 rounded-md border border-border p-3">
      <p className="text-[13px] font-medium">Workflow file</p>
      <p className="text-[13px] text-muted-foreground">
        Add this file to your repository at <span className="mono text-foreground">{w.path}</span>. It is short on purpose: the build steps live in a pinned action.
        {!saved && " Save the build mode first so Shiplet expects the results."}
      </p>
      <CodeBlock className="max-h-64">{w.content}</CodeBlock>
      <div className="flex flex-wrap items-center gap-2">
        <a href={w.commitUrl} target="_blank" rel="noreferrer noopener" className="inline-flex h-8 items-center rounded-md bg-primary px-3 text-[13px] font-medium text-primary-foreground hover:bg-primary/90">
          Commit on GitHub
        </a>
        <CopyButton text={w.content} label="Copy file" />
        <ExternalLink href={w.runsUrl} className="text-[13px]">See workflow runs</ExternalLink>
      </div>
      <p className="text-xs text-muted-foreground">Changing a build-time value needs the workflow to run again. A restart here only reuses the current image.</p>
    </div>
  );
}

function Environments() {
  const { project } = useProject();
  return (
    <Panel>
      <PanelHead title="Environments" />
      <div className="divide-y divide-border">
        {(["prod", "dev"] as const).map((n) => (
          <EnvRow key={n} name={n} env={project.envs.find((e) => e.name === n)} />
        ))}
      </div>
    </Panel>
  );
}

function EnvRow({ name, env }: { name: EnvName; env: Environment | undefined }) {
  const { project } = useProject();
  const [branch, setBranch] = useState(env?.branch ?? (name === "prod" ? "main" : "dev"));
  const path = envPath(project.slug, name);
  const refresh = () => void queryClient.invalidateQueries({ queryKey: ["project", project.slug] });
  const saveBranch = useMutation({
    mutationFn: () => api.patch(path, { branch: branch.trim() }),
    meta: { inline: true },
    onSuccess: () => {
      refresh();
      toast("Branch saved.");
    },
  });
  const toggle = useMutation({
    mutationFn: (enabled: boolean) => api.patch(path, { enabled }),
    onSuccess: refresh,
  });
  const err = saveBranch.error instanceof ApiError ? (saveBranch.error.fields.branch ?? saveBranch.error.message) : saveBranch.error?.message;
  const title = name === "prod" ? "Production" : "Dev";

  return (
    <div className="flex flex-col gap-3 p-3.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-[13px] font-semibold">{title}</h3>
        {name === "dev" && (
          <Confirm
            trigger={<Button variant={env?.enabled ? "outline" : "default"} size="sm">{env?.enabled ? "Turn off dev" : "Turn on dev"}</Button>}
            title={env?.enabled ? "Turn off dev?" : "Turn on dev?"}
            description={env?.enabled ? "The dev containers stop and the dev address stops working. Data volumes are kept." : <>Shiplet deploys the latest commit of <span className="mono">{branch}</span> to a separate address, with its own values and data.</>}
            confirmLabel={env?.enabled ? "Turn off dev" : "Turn on and deploy"}
            danger={!!env?.enabled}
            onConfirm={() => toggle.mutateAsync(!env?.enabled)}
          />
        )}
      </div>
      <form
        className="flex flex-wrap items-start gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          saveBranch.mutate();
        }}
      >
        <Field label="Branch" error={err} hint={name === "prod" ? "Pushes to this branch deploy to production." : "Pushes to this branch deploy to dev."} className="w-full max-w-xs">
          {(p) => <Input {...p} value={branch} onChange={(e) => setBranch(e.target.value)} className="mono" spellCheck={false} />}
        </Field>
        <Button type="submit" variant="outline" pending={saveBranch.isPending} disabled={!branch.trim() || branch.trim() === env?.branch} className="mt-5">Save branch</Button>
      </form>
    </div>
  );
}

function DangerZone() {
  const { project } = useProject();
  const navigate = useNavigate();
  const [typed, setTyped] = useState("");
  const [deleteData, setDeleteData] = useState(false);
  const del = useMutation({
    mutationFn: () => api.del(`/projects/${encodeURIComponent(project.slug)}`, { confirm: typed, deleteData }),
    onSuccess: async () => {
      toast(`${project.slug} is being deleted.`);
      await queryClient.invalidateQueries({ queryKey: ["projects"] });
      queryClient.removeQueries({ queryKey: ["project", project.slug] });
      void navigate({ to: "/" });
    },
  });
  return (
    <section aria-labelledby="danger" className="rounded-lg border border-destructive/50">
      <div className="border-b border-destructive/30 px-3.5 py-2.5">
        <h2 id="danger" className="text-[13px] font-semibold text-destructive">Danger zone</h2>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-3 p-3.5">
        <div className="max-w-xl">
          <p className="text-[13px] font-medium">Delete this project</p>
          <p className="text-[13px] text-muted-foreground">Stops production and dev and removes their addresses and saved values. Your repository on GitHub is not touched.</p>
        </div>
        <Confirm
          trigger={<Button variant="destructive-outline">Delete project</Button>}
          title={`Delete ${project.slug}?`}
          description="The sites go offline right away and the project is removed from Shiplet."
          confirmLabel="Delete project"
          danger
          canConfirm={typed === project.slug}
          onOpenChange={(o) => {
            if (!o) {
              setTyped("");
              setDeleteData(false);
            }
          }}
          onConfirm={() => del.mutateAsync()}
        >
          <Field label={`Type ${project.slug} to confirm`}>
            {(p) => <Input {...p} value={typed} onChange={(e) => setTyped(e.target.value)} className="mono" autoComplete="off" spellCheck={false} />}
          </Field>
          <div className="rounded-md border border-destructive/40 bg-danger-bg p-2.5">
            <CheckRow
              checked={deleteData}
              onChange={setDeleteData}
              tone="danger"
              label="Also delete the data volumes"
              hint={deleteData ? "Databases and uploaded files stored by this project will be erased. This cannot be undone." : "Leave unchecked to keep databases and uploaded files on the server."}
            />
          </div>
        </Confirm>
      </div>
    </section>
  );
}
