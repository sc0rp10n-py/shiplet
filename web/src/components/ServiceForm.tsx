import { Field, Input, Select, Textarea } from "@/components/ui/form";
import { frameworkLabel, typeLabel } from "@/lib/labels";
import { FRAMEWORKS, SERVICE_TYPES, type Framework, type ServiceInput, type ServiceType } from "@/lib/types";

const num = (s: string) => (s.trim() === "" ? undefined : Number(s));

/** Every field of a service. Empty text fields are left out of the value instead of being sent as "". */
export function ServiceForm({
  value, onChange, errors = {}, idPrefix = "svc",
}: {
  value: ServiceInput;
  onChange: (v: ServiceInput) => void;
  errors?: Record<string, string>;
  idPrefix?: string;
}) {
  const set = <K extends keyof ServiceInput>(k: K, v: ServiceInput[K]) => {
    const next = { ...value, [k]: v };
    if (v === "" || v === undefined) delete next[k];
    onChange(next);
  };
  const text = (k: "root" | "context" | "dockerfile" | "buildCommand" | "startCommand" | "releaseCommand" | "healthPath" | "schedule") => value[k] ?? "";
  const isWeb = value.type === "web";
  const isJob = value.type === "job";

  return (
    <div className="flex flex-col gap-3" data-prefix={idPrefix}>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <Field label="Name" error={errors.name} hint="Used in addresses and logs">
          {(p) => <Input {...p} value={value.name} onChange={(e) => set("name", e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-"))} spellCheck={false} />}
        </Field>
        <Field label="Type" error={errors.type}>
          {(p) => (
            <Select {...p} value={value.type} onChange={(e) => set("type", e.target.value as ServiceType)}>
              {SERVICE_TYPES.map((t) => <option key={t} value={t}>{typeLabel[t]}</option>)}
            </Select>
          )}
        </Field>
        <Field label="Framework" error={errors.framework}>
          {(p) => (
            <Select {...p} value={value.framework} onChange={(e) => set("framework", e.target.value as Framework)}>
              {FRAMEWORKS.map((f) => <option key={f} value={f}>{frameworkLabel[f]}</option>)}
            </Select>
          )}
        </Field>
      </div>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
        <Field label="Folder" error={errors.root} hint="Where the service lives in the repo">
          {(p) => <Input {...p} value={text("root")} onChange={(e) => set("root", e.target.value)} placeholder="." className="mono" spellCheck={false} />}
        </Field>
        <Field label="Port" error={errors.port} hint={isWeb ? "Inside its container. Projects never clash on ports" : "Only if it listens on one"}>
          {(p) => <Input {...p} type="number" inputMode="numeric" min={1} max={65535} value={value.port || ""} onChange={(e) => set("port", num(e.target.value))} className="mono" />}
        </Field>
        {isJob ? (
          <Field label="Schedule" error={errors.schedule} hint="Cron format, for example 0 3 * * *">
            {(p) => <Input {...p} value={text("schedule")} onChange={(e) => set("schedule", e.target.value)} className="mono" placeholder="0 3 * * *" spellCheck={false} />}
          </Field>
        ) : (
          <Field label="Release command" error={errors.releaseCommand} hint="Runs once before the new version starts, for example migrations">
            {(p) => <Input {...p} value={text("releaseCommand")} onChange={(e) => set("releaseCommand", e.target.value)} className="mono" spellCheck={false} />}
          </Field>
        )}
      </div>
      <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <Field label="Build command" error={errors.buildCommand} hint="Leave empty to use the default">
          {(p) => <Input {...p} value={text("buildCommand")} onChange={(e) => set("buildCommand", e.target.value)} className="mono" spellCheck={false} />}
        </Field>
        <Field label={isJob ? "Command to run" : "Start command"} error={errors.startCommand} hint="Leave empty to use the default">
          {(p) => <Input {...p} value={text("startCommand")} onChange={(e) => set("startCommand", e.target.value)} className="mono" spellCheck={false} />}
        </Field>
      </div>
      {isJob && (
        <Field label="Release command" error={errors.releaseCommand}>
          {(p) => <Input {...p} value={text("releaseCommand")} onChange={(e) => set("releaseCommand", e.target.value)} className="mono" spellCheck={false} />}
        </Field>
      )}
      <details className="group rounded-lg border">
        <summary className="cursor-pointer select-none px-3 py-1.5 text-[13px] font-medium">Advanced</summary>
        <div className="flex flex-col gap-3 border-t p-3">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            {isWeb && (
              <Field label="Health check path" error={errors.healthPath} hint="Must answer 200 before traffic switches">
                {(p) => <Input {...p} value={text("healthPath")} onChange={(e) => set("healthPath", e.target.value)} placeholder="/" className="mono" spellCheck={false} />}
              </Field>
            )}
            <Field label="Memory limit (MB)" error={errors.memoryMb}>
              {(p) => <Input {...p} type="number" inputMode="numeric" min={32} value={value.memoryMb ?? ""} onChange={(e) => set("memoryMb", num(e.target.value))} className="mono" />}
            </Field>
            <Field label="CPU limit" error={errors.cpus} hint="Cores, for example 0.5">
              {(p) => <Input {...p} type="number" inputMode="decimal" min={0.1} step={0.1} value={value.cpus ?? ""} onChange={(e) => set("cpus", num(e.target.value))} className="mono" />}
            </Field>
          </div>
          <Field label="Watch paths" error={errors.watchPaths} hint="One per line. The service is rebuilt only when files here change. Empty means every change.">
            {(p) => (
              <Textarea
                {...p}
                rows={3}
                value={(value.watchPaths ?? []).join("\n")}
                onChange={(e) => {
                  const lines = e.target.value.split("\n");
                  set("watchPaths", e.target.value.trim() ? lines : undefined);
                }}
                className="mono text-xs"
                spellCheck={false}
              />
            )}
          </Field>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label="Build context" error={errors.context} hint="Folder sent to the build. Use the repo root for workspaces.">
              {(p) => <Input {...p} value={text("context")} onChange={(e) => set("context", e.target.value)} placeholder="." className="mono" spellCheck={false} />}
            </Field>
            <Field label="Dockerfile" error={errors.dockerfile}>
              {(p) => <Input {...p} value={text("dockerfile")} onChange={(e) => set("dockerfile", e.target.value)} placeholder="Dockerfile" className="mono" spellCheck={false} />}
            </Field>
          </div>
        </div>
      </details>
    </div>
  );
}

export const blankService = (name = "", type: ServiceType = "web"): ServiceInput => ({ name, type, framework: "node", root: ".", context: "." });
