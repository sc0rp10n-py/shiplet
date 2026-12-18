import { RadioGroup, RadioItem, CheckRow, Field, Input, Select } from "@/components/ui/form";
import { Notice, Panel, PanelHead } from "@/components/ui/misc";
import { previewAddresses } from "@/lib/addresses";
import type { BuildMode, ServiceInput } from "@/lib/types";

interface Props {
  slug: string;
  slugError: string;
  branch: string;
  buildMode: BuildMode;
  main: string;
  deploy: boolean;
  services: ServiceInput[];
  varCount: number;
  /** Production values that are empty. */
  emptyProd: number;
  orphaned: number;
  baseDomain: string;
  serverErrors: Record<string, string>;
  onChange: (p: { slug?: string; branch?: string; buildMode?: BuildMode; main?: string; deploy?: boolean }) => void;
}

export function DeployStep(p: Props) {
  const webs = p.services.filter((s) => s.type === "web");
  const prod = previewAddresses(p.slug, p.services, p.main, "prod", p.baseDomain);
  const dev = previewAddresses(p.slug, p.services, p.main, "dev", p.baseDomain);
  const other = Object.entries(p.serverErrors).filter(([k]) => k !== "slug" && k !== "branch");

  return (
    <div className="grid grid-cols-1 gap-6 lg:grid-cols-[minmax(0,1fr)_minmax(0,22rem)]">
      <div className="flex flex-col gap-4">
        <Field label="Project name" error={p.slugError || p.serverErrors.slug} hint="Used in the address. Lowercase letters, numbers and dashes.">
          {(f) => <Input {...f} value={p.slug} onChange={(e) => p.onChange({ slug: e.target.value.toLowerCase() })} className="font-mono" spellCheck={false} autoCapitalize="none" />}
        </Field>
        <Field label="Production branch" error={p.serverErrors.branch} hint="Pushes to this branch deploy to production.">
          {(f) => <Input {...f} value={p.branch} onChange={(e) => p.onChange({ branch: e.target.value })} className="font-mono" spellCheck={false} />}
        </Field>
        {webs.length > 1 && (
          <Field label="Main web service" hint="This one gets the plain project address. The others get their name added.">
            {(f) => (
              <Select {...f} value={p.main} onChange={(e) => p.onChange({ main: e.target.value })}>
                {webs.map((w) => <option key={w.name} value={w.name}>{w.name}</option>)}
              </Select>
            )}
          </Field>
        )}
        <fieldset className="flex flex-col gap-2">
          <legend className="mb-1 text-[13px] font-medium">Where to build</legend>
          <RadioGroup value={p.buildMode} onValueChange={(v) => p.onChange({ buildMode: v as BuildMode })} className="flex flex-col gap-3" aria-label="Where to build">
            <RadioItem value="server" label="On this server" hint="The simple choice. Every push is built here, one build at a time." />
            <RadioItem value="actions" label="On GitHub Actions" hint="GitHub builds, the server only pulls images. You commit a small workflow file after the import." />
          </RadioGroup>
        </fieldset>
        {p.buildMode === "server" ? (
          <CheckRow label="Deploy production right after creating" checked={p.deploy} onChange={(v) => p.onChange({ deploy: v })} />
        ) : (
          <Notice tone="info">Nothing deploys until you commit the workflow file and it runs. The project page shows the file and a link to commit it.</Notice>
        )}
        {p.emptyProd > 0 && p.buildMode === "server" && p.deploy && (
          <Notice tone="warn" title={`${p.emptyProd} production ${p.emptyProd === 1 ? "value is" : "values are"} empty`}>
            An app that needs one of them may fail on its first deploy. Go back to Values to fill them in, or turn off the deploy and add them after the import.
          </Notice>
        )}
        {p.orphaned > 0 && (
          <Notice tone="warn">{p.orphaned} saved {p.orphaned === 1 ? "value belongs" : "values belong"} to a service that no longer exists and will be skipped.</Notice>
        )}
        {other.length > 0 && (
          <Notice tone="danger" title="Shiplet could not accept this">
            <ul>{other.map(([k, v]) => <li key={k}>{k}: {v}</li>)}</ul>
          </Notice>
        )}
      </div>

      <Panel className="self-start">
        <PanelHead title="Addresses it will get" />
        <div className="flex flex-col gap-3 p-3.5 text-[13px]">
          <div>
            <p className="text-xs font-medium text-muted-foreground">Production</p>
            {prod.length === 0 ? <p className="mt-1 text-muted-foreground">No public service, so no address.</p> : (
              <ul className="mt-1 flex flex-col gap-1">{prod.map((a) => <li key={a.host}><span className="font-mono break-all">{a.host}</span> <span className="text-muted-foreground">{a.service}</span></li>)}</ul>
            )}
          </div>
          <div>
            <p className="text-xs font-medium text-muted-foreground">Dev, if you turn it on later</p>
            <ul className="mt-1 flex flex-col gap-1 text-muted-foreground">{dev.map((a) => <li key={a.host} className="font-mono break-all">{a.host}</li>)}</ul>
          </div>
          <p className="border-t border-border pt-2 text-xs text-muted-foreground">
            {p.services.length} {p.services.length === 1 ? "service" : "services"}, {p.varCount} {p.varCount === 1 ? "value" : "values"}. You can add your own domain after the import.
          </p>
        </div>
      </Panel>
    </div>
  );
}
