import { Trash2 } from "lucide-react";
import { useState } from "react";
import { EnvPaste } from "@/components/EnvPaste";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/form";
import { Badge, Notice, Panel, PanelHead } from "@/components/ui/misc";
import { isPublicKey, maskValue } from "@/lib/dotenv";
import { defaultEnvChoice, emptyVars, envFileTarget, varsFromEnvFiles, type EnvChoice, type EnvFile, type StagedVar, type VarEnv } from "./draft";

const ENV_LABEL: Record<VarEnv, string> = { prod: "Production", dev: "Dev" };
const KIND_LABEL: Record<EnvFile["kind"], string> = { prod: "Production file", dev: "Dev file", test: "Test file", example: "Example file" };

interface ServiceRef {
  name: string;
  root: string;
}

export function ValuesStep({
  services,
  vars,
  onChange,
  envFiles,
  choices,
  onChoice,
}: {
  services: ServiceRef[];
  /** Values the user pasted. The values of the repository files are staged from `envFiles` and `choices`. */
  vars: StagedVar[];
  onChange: (v: StagedVar[]) => void;
  envFiles: EnvFile[];
  choices: Record<string, EnvChoice>;
  onChoice: (path: string, choice: EnvChoice) => void;
}) {
  const [env, setEnv] = useState<VarEnv>("prod");
  const targets = [{ value: "", label: "Shared by all services" }, ...services.map((s) => ({ value: s.name, label: s.name }))];
  const id = (v: Pick<StagedVar, "env" | "service" | "key">) => `${v.env}\u0000${v.service}\u0000${v.key}`;
  const add = (service: string, entries: { key: string; value: string; buildTime: boolean }[]) => {
    const incoming = entries.map((e) => ({ ...e, service, env }));
    const replaced = new Set(incoming.map(id));
    onChange([...vars.filter((v) => !replaced.has(id(v))), ...incoming]);
  };
  const importable = envFiles.filter((f) => f.vars.length > 0 || f.problems.length > 0);
  // What would be saved: files first, so a pasted value replaces one from a file.
  const empty = emptyVars([...varsFromEnvFiles(envFiles, choices, services), ...vars]);
  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">
        Values are encrypted on the server. After the import you can show one on the project's Environment tab. You can skip this and add values after the import. Anything you paste below goes to the environment you pick, production by default.
      </Notice>
      {empty.length > 0 && <EmptyWarning empty={empty} />}

      {importable.length > 0 && (
        <Panel>
          <PanelHead id="env-files" title={`Found in the repository (${importable.length})`}>
            <span className="text-xs text-muted-foreground">Pick where each file goes. The values stay sealed.</span>
          </PanelHead>
          <ul className="divide-y" aria-labelledby="env-files">
            {importable.map((f) => (
              <EnvFileRow key={f.path} file={f} services={services} choice={choices[f.path] ?? defaultEnvChoice(f, services)} onChoice={(c) => onChoice(f.path, c)} />
            ))}
          </ul>
        </Panel>
      )}

      <div className="flex flex-col gap-1">
        <label htmlFor="paste-env" className="text-[13px] font-medium">Add pasted values to</label>
        <Select id="paste-env" value={env} onChange={(e) => setEnv(e.target.value as VarEnv)} className="w-52">
          <option value="prod">{ENV_LABEL.prod}</option>
          <option value="dev">{ENV_LABEL.dev}</option>
        </Select>
      </div>
      <EnvPaste targets={targets} onAdd={add} addLabel={`Add to ${ENV_LABEL[env].toLowerCase()}`} />
      {vars.length > 0 && (
        <section aria-labelledby="staged" className="rounded-lg border border-border bg-card">
          <h3 id="staged" className="border-b border-border px-3.5 py-2 text-[13px] font-semibold">Ready to save ({vars.length})</h3>
          <ul className="max-h-72 divide-y divide-border overflow-auto">
            {vars.map((v) => (
              <li key={id(v)} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3.5 py-1.5 text-[13px]">
                <span className="font-mono min-w-0 flex-1 basis-40 truncate font-medium">{v.key}</span>
                <span className="font-mono text-xs text-muted-foreground">{maskValue(v.value)}</span>
                {v.value.trim() === "" && <Badge tone="warn">Empty</Badge>}
                <span className="w-24 text-muted-foreground">{v.service || "Shared"}</span>
                <Badge tone={v.env === "prod" ? "neutral" : "info"}>{ENV_LABEL[v.env]}</Badge>
                {v.buildTime && <Badge>Available at build</Badge>}
                {isPublicKey(v.key) && <Badge tone="warn">Visible to visitors</Badge>}
                <Button size="icon" variant="ghost" aria-label={`Remove ${v.key} from ${ENV_LABEL[v.env]}`} onClick={() => onChange(vars.filter((x) => x !== v))}>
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

function EnvFileRow({ file, services, choice, onChoice }: { file: EnvFile; services: ServiceRef[]; choice: EnvChoice; onChoice: (c: EnvChoice) => void }) {
  const target = envFileTarget(file, services);
  const where = file.dir === "." ? "Shared by all services" : target.found ? `Service ${target.service}` : "No service lives in this folder, so the values would be shared";
  const hasPublic = file.vars.some((v) => isPublicKey(v.key));
  const emptyKeys = file.kind === "example" ? [] : file.vars.filter((v) => v.empty).map((v) => v.key);
  const selectId = `env-file-${file.path}`;
  return (
    <li className="flex flex-col gap-1 px-3.5 py-2.5 text-[13px]">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        <span className="font-mono min-w-0 flex-1 basis-48 truncate font-medium" title={file.path}>{file.path}</span>
        <Badge>{KIND_LABEL[file.kind]}</Badge>
        <span className="text-xs text-muted-foreground">{file.vars.length} {file.vars.length === 1 ? "value" : "values"}</span>
        <label htmlFor={selectId} className="sr-only">Import {file.path} into</label>
        <Select id={selectId} value={choice} onChange={(e) => onChoice(e.target.value as EnvChoice)} className="w-44">
          <option value="prod">Import to production</option>
          <option value="dev">Import to dev</option>
          <option value="skip">Do not import</option>
        </Select>
      </div>
      <p className="text-xs text-muted-foreground">
        {where}.
        {file.kind === "test" && " Shiplet has no test environment, so this file is skipped unless you pick one."}
        {file.kind === "example" && " An example file has names only, so values would be empty."}
        {choice !== "skip" && hasPublic && " Some names are built into the page and visible to visitors."}
      </p>
      {choice !== "skip" && emptyKeys.length > 0 && (
        <p className="text-xs text-warn">
          {emptyKeys.length} {emptyKeys.length === 1 ? "value is" : "values are"} empty in this file: {listKeys(emptyKeys)}.
        </p>
      )}
      {file.problems.length > 0 && (
        <p className="text-xs text-warn">
          {file.problems.slice(0, 3).join(". ")}
          {file.problems.length > 3 && `. And ${file.problems.length - 3} more.`}
        </p>
      )}
    </li>
  );
}

const listKeys = (keys: string[], max = 6) => keys.slice(0, max).join(", ") + (keys.length > max ? ` and ${keys.length - max} more` : "");

/** Empty values are saved as they are, and most apps treat them as not set. */
function EmptyWarning({ empty }: { empty: StagedVar[] }) {
  const byEnv = (env: VarEnv) => [...new Set(empty.filter((v) => v.env === env).map((v) => v.key))];
  const groups = (["prod", "dev"] as const).map((env) => ({ env, keys: byEnv(env) })).filter((g) => g.keys.length > 0);
  return (
    <Notice tone="warn" title={`${empty.length} ${empty.length === 1 ? "value is" : "values are"} empty`}>
      <p>An empty value is saved as it is, and most apps read it as not set. Fill them in below or after the import, or remove the blank lines from the file.</p>
      <ul className="mt-1 list-disc pl-4">
        {groups.map((g) => (
          <li key={g.env}>
            <span className="font-medium">{ENV_LABEL[g.env]}:</span> <span className="font-mono">{listKeys(g.keys)}</span>
          </li>
        ))}
      </ul>
    </Notice>
  );
}
