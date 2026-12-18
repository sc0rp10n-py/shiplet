import { Upload } from "lucide-react";
import { useId, useMemo, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Checkbox, Select, Textarea } from "@/components/ui/form";
import { Badge, Notice } from "@/components/ui/misc";
import { isPublicKey, maskValue, parseDotenv } from "@/lib/dotenv";
import { cn } from "@/lib/utils";

export interface EnvEntry {
  key: string;
  value: string;
  buildTime: boolean;
}
export interface EnvTarget {
  value: string;
  label: string;
}

/**
 * Paste or upload a whole .env file, see what was understood, then add it.
 * Values are masked in the preview. Keys that end up in the browser are flagged.
 */
export function EnvPaste({
  targets,
  onAdd,
  addLabel = "Add values",
  disabled,
}: {
  targets: EnvTarget[];
  onAdd: (target: string, entries: EnvEntry[]) => Promise<unknown> | void;
  addLabel?: string;
  disabled?: boolean;
}) {
  const [text, setText] = useState("");
  const [target, setTarget] = useState(targets[0]?.value ?? "");
  const [build, setBuild] = useState<Record<string, boolean>>({});
  const [pending, setPending] = useState(false);
  const file = useRef<HTMLInputElement>(null);
  const targetId = useId();
  const taId = useId();
  const parsed = useMemo(() => parseDotenv(text), [text]);
  const hasPublic = parsed.entries.some((e) => isPublicKey(e.key));
  const effectiveTarget = targets.some((t) => t.value === target) ? target : (targets[0]?.value ?? "");

  const isBuild = (key: string) => build[key] ?? isPublicKey(key);

  async function add() {
    setPending(true);
    try {
      await onAdd(effectiveTarget, parsed.entries.map((e) => ({ key: e.key, value: e.value, buildTime: isBuild(e.key) })));
      setText("");
      setBuild({});
    } finally {
      setPending(false);
    }
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <label htmlFor={taId} className="text-[13px] font-medium">Paste a .env file</label>
        <Textarea
          id={taId}
          value={text}
          onChange={(e) => setText(e.target.value)}
          rows={5}
          placeholder={"DATABASE_URL=postgres://...\nSECRET_KEY=..."}
          spellCheck={false}
          autoCapitalize="none"
          autoComplete="off"
          className="mono text-xs"
          disabled={disabled}
        />
        <div className="flex flex-wrap items-center gap-2">
          <input
            ref={file}
            type="file"
            className="sr-only"
            tabIndex={-1}
            aria-label="Choose a .env file"
            onChange={async (e) => {
              const f = e.target.files?.[0];
              if (f) setText(await f.text());
              e.target.value = "";
            }}
          />
          <Button size="sm" variant="outline" onClick={() => file.current?.click()} disabled={disabled}>
            <Upload aria-hidden /> Upload a file
          </Button>
          <span className="text-xs text-muted-foreground">Values are sent to your server and stored encrypted. Show one from the list below.</span>
        </div>
      </div>

      {parsed.errors.length > 0 && (
        <Notice tone="warn" title={`${parsed.errors.length} ${parsed.errors.length === 1 ? "line" : "lines"} skipped`}>
          <ul className="mt-0.5">
            {parsed.errors.slice(0, 5).map((e) => (
              <li key={e.line}>Line {e.line}: {e.message}</li>
            ))}
            {parsed.errors.length > 5 && <li>and {parsed.errors.length - 5} more</li>}
          </ul>
        </Notice>
      )}

      {parsed.entries.length > 0 && (
        <>
          <div className="overflow-hidden rounded-md border border">
            <ul className="max-h-64 divide-y divide-border overflow-auto" aria-label="Values found">
              {parsed.entries.map((e) => (
                <li key={e.key} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 text-[13px]">
                  <span className="mono min-w-0 flex-1 basis-40 truncate font-medium">{e.key}</span>
                  <span className="mono text-xs text-muted-foreground">{maskValue(e.value)}</span>
                  {e.overrides && <Badge>Repeated, last one used</Badge>}
                  {isPublicKey(e.key) && <Badge tone="warn">Visible to visitors</Badge>}
                  <label className="flex items-center gap-1.5 text-xs">
                    <Checkbox
                      checked={isBuild(e.key)}
                      onCheckedChange={(v) => setBuild((b) => ({ ...b, [e.key]: v === true }))}
                      aria-label={`${e.key} available at build`}
                    />
                    Available at build
                  </label>
                </li>
              ))}
            </ul>
          </div>
          {hasPublic && (
            <Notice tone="warn" title="Some of these end up in the browser">
              Names starting with <span className="mono">NEXT_PUBLIC_</span> or <span className="mono">VITE_</span> are built into the page, so anyone who visits can read them. Do not put secrets there.
            </Notice>
          )}
          <div className={cn("flex flex-wrap items-end gap-3")}>
            {targets.length > 1 && (
              <div className="flex flex-col gap-1">
                <label htmlFor={targetId} className="text-[13px] font-medium">Apply to</label>
                <Select id={targetId} value={effectiveTarget} onChange={(e) => setTarget(e.target.value)} className="w-52">
                  {targets.map((t) => <option key={t.value} value={t.value}>{t.label}</option>)}
                </Select>
              </div>
            )}
            <Button pending={pending} disabled={disabled} onClick={() => void add()}>
              {addLabel} ({parsed.entries.length})
            </Button>
          </div>
        </>
      )}
    </div>
  );
}

