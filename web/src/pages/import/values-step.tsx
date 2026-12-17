import { Trash2 } from "lucide-react";
import { EnvPaste } from "@/components/EnvPaste";
import { Button } from "@/components/ui/button";
import { Badge, Notice } from "@/components/ui/misc";
import { isPublicKey, maskValue } from "@/lib/dotenv";
import type { StagedVar } from "./draft";

export function ValuesStep({ services, vars, onChange }: { services: string[]; vars: StagedVar[]; onChange: (v: StagedVar[]) => void }) {
  const targets = [{ value: "", label: "Shared by all services" }, ...services.map((s) => ({ value: s, label: s }))];
  const add = (service: string, entries: { key: string; value: string; buildTime: boolean }[]) => {
    const incoming = entries.map((e) => ({ ...e, service }));
    const replaced = new Set(incoming.map((e) => `${e.service}\u0000${e.key}`));
    onChange([...vars.filter((v) => !replaced.has(`${v.service}\u0000${v.key}`)), ...incoming]);
  };
  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        These are values for production. They are encrypted on the server and can not be read back. Dev gets its own set later. You can skip this and add values after the import.
      </Notice>
      <EnvPaste targets={targets} onAdd={add} addLabel="Add to this project" />
      {vars.length > 0 && (
        <section aria-labelledby="staged" className="rounded-lg border border-border bg-card">
          <h3 id="staged" className="border-b border-border px-3.5 py-2 text-[13px] font-semibold">Ready to save ({vars.length})</h3>
          <ul className="max-h-72 divide-y divide-border overflow-auto">
            {vars.map((v) => (
              <li key={`${v.service}/${v.key}`} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-1.5 text-[13px]">
                <span className="font-mono min-w-0 flex-1 basis-40 truncate font-medium">{v.key}</span>
                <span className="font-mono text-xs text-muted-foreground">{maskValue(v.value)}</span>
                <span className="w-24 text-muted-foreground">{v.service || "Shared"}</span>
                {v.buildTime && <Badge>Available at build</Badge>}
                {isPublicKey(v.key) && <Badge tone="warn">Visible to visitors</Badge>}
                <Button size="icon" variant="ghost" aria-label={`Remove ${v.key}`} onClick={() => onChange(vars.filter((x) => x !== v))}>
                  <Trash2 aria-hidden />
                </Button>
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}
