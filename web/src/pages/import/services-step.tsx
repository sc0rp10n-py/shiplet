import { Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { blankService, ServiceForm } from "@/components/ServiceForm";
import { Button } from "@/components/ui/button";
import { Badge, Notice, Skeleton } from "@/components/ui/misc";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { frameworkLabel, typeShort } from "@/lib/labels";
import type { Scan, ScanResult } from "@/lib/types";
import { cn } from "@/lib/utils";
import { newKey, type DraftService, type ScanDraft, type ServiceErrors } from "./draft";

interface Props {
  scan: Scan | undefined;
  draft: ScanDraft | null;
  config: ScanResult["config"];
  source: string;
  errors: ServiceErrors;
  onSource: (path: string) => void;
  onServices: (list: DraftService[]) => void;
  onRescan: () => void;
}

export function ServicesStep({ scan, draft, config, source, errors, onSource, onServices, onRescan }: Props) {
  const [open, setOpen] = useState<Record<string, boolean>>({});

  if (!scan || scan.status === "pending" || (scan.status === "done" && !draft)) {
    return (
      <div className="flex flex-col gap-2" role="status" aria-live="polite">
        <p className="text-[13px] text-muted-foreground">Looking through the repository for things to run. This usually takes a few seconds.</p>
        {[0, 1].map((i) => <Skeleton key={i} className="h-20 w-full" />)}
      </div>
    );
  }
  if (scan.status === "failed" || !draft) {
    return (
      <Notice tone="danger" title="The scan failed" action={<Button variant="outline" size="sm" onClick={onRescan}>Scan again</Button>}>
        {scan.error || "Shiplet could not read this repository."}
      </Notice>
    );
  }

  const compose = draft.composeFiles.find((c) => c.path === source);
  const list = compose ? compose.services : draft.services;
  const editable = !compose;
  const update = (key: string, fn: (s: DraftService) => DraftService) => onServices(list.map((s) => (s.key === key ? fn(s) : s)));

  return (
    <div className="flex flex-col gap-4">
      {config && (
        <Notice tone="info" title={<>Using <span className="font-mono">{config.path}</span> from the repository</>}>
          {config.compose
            ? <>It picks <span className="font-mono">{config.compose}</span>. You can still change the services before you continue.</>
            : "The services below come from that file. You can still change them here before you continue."}
        </Notice>
      )}
      {draft.composeFiles.length > 0 && (
        <fieldset className="rounded-lg border border-border bg-card p-4 shadow-xs">
          <legend className="px-1 text-[13px] font-semibold">Where should the services come from?</legend>
          <RadioGroup value={source} onValueChange={onSource} className="flex flex-col gap-3" aria-label="Source of services">
            <Choice value="" title={`The ${draft.services.length} ${draft.services.length === 1 ? "service" : "services"} Shiplet found`} hint="Shiplet builds each one with its own Dockerfile or a template." />
            {draft.composeFiles.map((c) => (
              <div key={c.path}>
                <Choice
                  value={c.path}
                  disabled={c.problems.length > 0}
                  title={<>Use <span className="font-mono">{c.path}</span> from the repository</>}
                  hint={c.services.length ? `${c.services.length} ${c.services.length === 1 ? "service" : "services"} in this file` : "No services could be read"}
                />
                {c.problems.length > 0 && (
                  <Notice tone="warn" title="Shiplet cannot use this file as it is" className="mt-2 ml-6">
                    <ul className="list-disc pl-4">{c.problems.map((p, i) => <li key={i}>{p}</li>)}</ul>
                    <p className="mt-1 text-muted-foreground">Change the file in the repository, push, then scan again.</p>
                  </Notice>
                )}
              </div>
            ))}
          </RadioGroup>
        </fieldset>
      )}

      {list.length === 0 && (
        <Notice tone="warn" title="No services found">
          Shiplet did not recognize anything to run. Add a service by hand, or add a Dockerfile to the repository and scan again.
        </Notice>
      )}

      <ul className="flex flex-col gap-3">
        {list.map((s) => {
          const e = errors[s.key] ?? {};
          const isOpen = open[s.key] || Object.keys(e).length > 0;
          return (
            <li key={s.key} className={cn("rounded-lg border bg-card shadow-xs", Object.keys(e).length ? "border-danger/60" : "border-border")}>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-2.5">
                <div className="min-w-0 flex-1 basis-56">
                  <p className="flex flex-wrap items-center gap-2 font-semibold">
                    {s.input.name || <span className="text-muted-foreground">Unnamed service</span>}
                    <Badge>{typeShort[s.input.type]}</Badge>
                  </p>
                  <p className="text-xs text-muted-foreground">
                    {frameworkLabel[s.input.framework]} · folder <span className="font-mono">{s.input.root || "."}</span>
                    {s.input.port ? <> · port <span className="font-mono">{s.input.port}</span></> : null}
                    {s.input.type === "job" && s.input.schedule ? <> · <span className="font-mono">{s.input.schedule}</span></> : null}
                  </p>
                </div>
                <Button variant="outline" size="sm" aria-expanded={isOpen} onClick={() => setOpen((o) => ({ ...o, [s.key]: !isOpen }))}>{isOpen ? "Close" : "Edit"}</Button>
                {editable && (
                  <Button size="icon" variant="ghost" aria-label={`Remove ${s.input.name || "service"}`} onClick={() => onServices(list.filter((x) => x.key !== s.key))}>
                    <Trash2 aria-hidden />
                  </Button>
                )}
              </div>
              {s.notes.length > 0 && (
                <ul className="border-t border-border px-3.5 py-2 text-[13px] text-muted-foreground">
                  {s.notes.map((n, i) => <li key={i}>{n}</li>)}
                </ul>
              )}
              {isOpen && (
                <div className="border-t border-border p-3.5">
                  <ServiceForm value={s.input} onChange={(input) => update(s.key, (x) => ({ ...x, input }))} errors={e} idPrefix={s.key} />
                </div>
              )}
            </li>
          );
        })}
      </ul>
      {editable && (
        <Button
          variant="outline"
          className="self-start"
          onClick={() => {
            const key = newKey();
            onServices([...list, { key, input: blankService(`service-${list.length + 1}`), notes: [] }]);
            setOpen((o) => ({ ...o, [key]: true }));
          }}
        >
          <Plus aria-hidden /> Add a service
        </Button>
      )}
    </div>
  );
}

function Choice({ value, title, hint, disabled }: { value: string; title: React.ReactNode; hint: string; disabled?: boolean }) {
  const id = `src-${value || "scan"}`;
  return (
    <div className="flex items-start gap-2">
      <RadioGroupItem id={id} value={value} disabled={disabled} className="mt-0.5" />
      <label htmlFor={id} className={cn("text-[13px] leading-snug", disabled && "text-muted-foreground")}>
        <span className="font-medium">{title}</span>
        <span className="block text-xs text-muted-foreground">{hint}</span>
      </label>
    </div>
  );
}
