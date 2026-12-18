import { useMutation, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Confirm } from "@/components/ui/confirm";
import { CheckRow, RadioGroup, RadioItem } from "@/components/ui/form";
import { Badge, ErrorState, Notice, Panel, PanelHead, Skeleton } from "@/components/ui/misc";
import { api, ApiError, errorMessage } from "@/lib/api";
import { frameworkLabel, cleanService, typeShort } from "@/lib/labels";
import { queryClient, scanQuery } from "@/lib/queries";
import { toast } from "@/lib/toast";
import type { ServiceInput } from "@/lib/types";
import { useProject } from "./context";
import { compareServices, isChosen, notInCompose, planSteps, removesAll, type SyncChoices, type SyncRow, type SyncStep } from "./service-sync";

/**
 * Settings panel: read the repository again and bring the project's services
 * in line with what Shiplet finds there. Nothing runs differently until the
 * next deploy, which reads the saved services (and the Compose file).
 */
export function ServicesSource() {
  const { project, envData } = useProject();
  const repoId = project.repoId;
  const prod = project.envs.find((e) => e.name === "prod");
  const branch = prod?.branch || project.defaultBranch || "main";
  const current = project.composeFile ?? "";

  const [asked, setAsked] = useState(false);
  const [picked, setPicked] = useState<string | null>(null);
  const [choices, setChoices] = useState<SyncChoices>({});

  const start = useMutation({
    mutationFn: () => api.post(`/repos/${repoId}/scan`, { branch }),
    meta: { inline: true },
    onSuccess: () => {
      setPicked(null);
      setChoices({});
      void queryClient.invalidateQueries({ queryKey: ["scan", repoId, branch] });
      setAsked(true);
    },
  });
  const scanQ = useQuery({ ...scanQuery(repoId ?? 0, branch), enabled: asked && repoId !== undefined });
  const scan = scanQ.data;
  const result = scan?.status === "done" ? scan.result : undefined;

  const composeFiles = result?.composeFiles ?? [];
  // The Compose file the project uses may be gone from the repository by now.
  const source = picked ?? (composeFiles.some((c) => c.path === current && c.problems.length === 0) ? current : "");
  const fromCompose = source !== "";
  const found: ServiceInput[] = result
    ? (fromCompose ? composeFiles.find((c) => c.path === source)?.services ?? [] : result.services).map((p) => p.service)
    : [];
  const rows = compareServices(project.services, found);
  const steps = planSteps(rows, choices, fromCompose);
  const sourceChanged = source !== current;
  const stranded = fromCompose ? notInCompose(rows, choices) : [];
  const emptied = removesAll(rows, choices, fromCompose);
  const removing = steps.filter((s) => s.op === "remove").length;
  const blocked = stranded.length > 0 || emptied || (fromCompose && found.length === 0);
  const canApply = (steps.length > 0 || sourceChanged) && !blocked;

  const apply = useMutation({
    mutationFn: async () => {
      const base = `/projects/${encodeURIComponent(project.slug)}/services`;
      for (const s of steps) {
        try {
          await run(base, s);
        } catch (e) {
          throw new Error(`${stepName(s)}: ${detail(e)}`, { cause: e });
        }
      }
      if (sourceChanged) await api.patch(`/projects/${encodeURIComponent(project.slug)}`, { composeFile: source });
    },
    meta: { inline: true },
    onSuccess: () => {
      setPicked(null);
      setChoices({});
      toast("Services saved. The next deploy uses them.");
    },
    // Steps that went through are in the project already, so show it either way.
    onSettled: () => void queryClient.invalidateQueries({ queryKey: ["project", project.slug] }),
  });

  const label = "Save for the next deploy";

  return (
    <Panel>
      <PanelHead title="Services">
        {result && <Button variant="outline" size="sm" pending={start.isPending} onClick={() => start.mutate()}>Scan again</Button>}
      </PanelHead>
      <div className="flex flex-col gap-4 p-3.5">
        <p className="text-[13px] text-muted-foreground">
          {current
            ? <>Services come from <span className="mono text-foreground">{current}</span> in the repository.</>
            : "Shiplet keeps the list of services itself."}{" "}
          Read the <span className="mono">{branch}</span> branch again to find services that are new, changed or gone, and pick what to keep. The next deploy follows what you save here.
        </p>
        {envData?.pendingChanges && <Notice tone="warn" title="Redeploy to apply">Some changes are saved but not running yet.</Notice>}

        {repoId === undefined && <Notice tone="warn">Shiplet does not know which repository this project came from, so it cannot scan it.</Notice>}
        {!asked && repoId !== undefined && (
          <div>
            <Button variant="outline" pending={start.isPending} onClick={() => start.mutate()}>Scan the repository</Button>
          </div>
        )}
        {start.error && <Notice tone="danger">{start.error.message}</Notice>}
        {asked && scanQ.isError && <ErrorState error={scanQ.error} onRetry={() => void scanQ.refetch()} />}
        {asked && (scanQ.isPending || scan?.status === "pending") && (
          <div className="flex flex-col gap-2" role="status" aria-live="polite">
            <p className="text-[13px] text-muted-foreground">Looking through the repository. This usually takes a few seconds.</p>
            <Skeleton className="h-16 w-full" />
          </div>
        )}
        {scan?.status === "failed" && (
          <Notice tone="danger" title="The scan failed" action={<Button variant="outline" size="sm" onClick={() => start.mutate()}>Scan again</Button>}>
            {scan.error || "Shiplet could not read this repository."}
          </Notice>
        )}

        {result && (
          <>
            {result.config && (
              <Notice tone="info" title={<>The repository has <span className="mono">{result.config.path}</span></>}>
                Its services are the ones listed below as found.
              </Notice>
            )}
            {current && !composeFiles.some((c) => c.path === current) && (
              <Notice tone="warn" title={<><span className="mono">{current}</span> is not in the repository any more</>}>
                Pick another source below, or the next deploy fails.
              </Notice>
            )}

            <fieldset className="flex flex-col gap-3">
              <legend className="mb-2 text-[13px] font-medium">Where should the services come from?</legend>
              <RadioGroup value={source} onValueChange={(v) => { setPicked(v); setChoices({}); }} className="flex flex-col gap-3" aria-label="Source of services">
                <RadioItem
                  value=""
                  label={`The ${result.services.length} ${result.services.length === 1 ? "service" : "services"} Shiplet found`}
                  hint="Shiplet builds each one with its own Dockerfile or a template."
                />
                {composeFiles.map((c) => (
                  <div key={c.path}>
                    <RadioItem
                      value={c.path}
                      disabled={c.problems.length > 0}
                      label={<>Use <span className="mono">{c.path}</span> from the repository</>}
                      hint={c.services.length ? `${c.services.length} ${c.services.length === 1 ? "service" : "services"} in this file` : "No services could be read"}
                    />
                    {c.problems.length > 0 && (
                      <Notice tone="warn" title="Shiplet cannot use this file as it is" className="mt-2 ml-6">
                        <ul className="list-disc pl-4">{c.problems.map((p, i) => <li key={i}>{p}</li>)}</ul>
                      </Notice>
                    )}
                  </div>
                ))}
              </RadioGroup>
            </fieldset>

            <ul className="divide-y divide-border rounded-md border border-border">
              {rows.length === 0 && <li className="p-3 text-[13px] text-muted-foreground">Nothing found, and the project has no services.</li>}
              {rows.map((r) => (
                <SyncItem key={r.name} row={r} chosen={isChosen(r, choices, fromCompose)} onChange={(v) => setChoices((c) => ({ ...c, [r.name]: v }))} />
              ))}
            </ul>

            {fromCompose && found.length === 0 && <Notice tone="warn">This file has no services Shiplet can run. Pick another source.</Notice>}
            {stranded.length > 0 && (
              <Notice tone="warn" title="Not in this Compose file">
                {stranded.join(", ")} {stranded.length === 1 ? "is" : "are"} not in <span className="mono">{source}</span>, so a deploy would fail. Tick remove for {stranded.length === 1 ? "it" : "them"}.
              </Notice>
            )}
            {emptied && !stranded.length && found.length > 0 && <Notice tone="warn">A project needs at least one service. Keep one, or delete the project instead.</Notice>}
            {apply.error && <Notice tone="danger" title="Not everything was saved">{apply.error.message} What went through is saved already. Fix this and save again.</Notice>}

            <div className="flex flex-wrap items-center gap-3">
              {removing > 0 ? (
                <Confirm
                  trigger={<Button disabled={!canApply} pending={apply.isPending}>{label}</Button>}
                  title={`Remove ${removing} ${removing === 1 ? "service" : "services"}?`}
                  description="They stop running at the next deploy and their values are deleted. Data volumes are kept."
                  confirmLabel="Save and remove"
                  danger
                  onConfirm={() => apply.mutateAsync()}
                />
              ) : (
                <Button disabled={!canApply} pending={apply.isPending} onClick={() => apply.mutate()}>{label}</Button>
              )}
              <span className="text-xs text-muted-foreground">{summary(steps, sourceChanged)}</span>
            </div>
          </>
        )}
      </div>
    </Panel>
  );
}

function SyncItem({ row, chosen, onChange }: { row: SyncRow; chosen: boolean; onChange: (v: boolean) => void }) {
  const s = row.found ?? row.existing!;
  const meta = (
    <span className="block text-xs text-muted-foreground">
      {frameworkLabel[s.framework]} · folder <span className="mono">{s.root || "."}</span>
      {s.port ? <> · port <span className="mono">{s.port}</span></> : null}
    </span>
  );
  const head = (
    <span className="flex flex-wrap items-center gap-2 font-medium">
      {row.name} <Badge>{typeShort[s.type]}</Badge>
    </span>
  );
  return (
    <li className="p-3">
      {row.kind === "same" ? (
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="text-sm">{head}{meta}</div>
          <Badge tone="ok">Already added</Badge>
        </div>
      ) : (
        <CheckRow
          checked={chosen}
          onChange={onChange}
          tone={row.kind === "missing" ? "danger" : undefined}
          label={
            <>
              {head}
              {meta}
            </>
          }
          hint={
            row.kind === "new" ? <Badge tone="info" className="mt-1">New, add it</Badge>
            : row.kind === "changed" ? <>Update to what Shiplet found. Differs in <span className="mono">{row.changes.join(", ")}</span>. Leave it unticked to keep your settings.</>
            : "Not found in the repository. Tick to remove it from the project."
          }
        />
      )}
    </li>
  );
}

function run(base: string, s: SyncStep) {
  switch (s.op) {
    case "add": return api.post(base, cleanService(s.input));
    case "update": return api.put(`${base}/${s.id}`, cleanService(s.input));
    case "remove": return api.del(`${base}/${s.id}`);
  }
}

const stepName = (s: SyncStep) => (s.op === "remove" ? s.name : s.input.name);

/** The message of a failed step, with the first field error when the server named one. */
function detail(e: unknown): string {
  if (e instanceof ApiError) {
    const first = Object.entries(e.fields)[0];
    if (first) return `${first[0]} ${first[1]}`;
  }
  return errorMessage(e);
}

function summary(steps: SyncStep[], sourceChanged: boolean): string {
  const n = (op: SyncStep["op"]) => steps.filter((s) => s.op === op).length;
  const parts = [
    n("add") && `add ${n("add")}`,
    n("update") && `update ${n("update")}`,
    n("remove") && `remove ${n("remove")}`,
    sourceChanged && "change the source",
  ].filter(Boolean);
  return parts.length ? `Will ${parts.join(", ")}.` : "Nothing to change.";
}
