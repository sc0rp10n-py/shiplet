import { Ban, CircleCheck, CircleDashed, CircleHelp, CircleX, History, LoaderCircle, RotateCw, SkipForward, Square } from "lucide-react";
import type { ComponentType } from "react";
import type { DeployStatus, EnvName, ServerService } from "@/lib/types";
import { cn } from "@/lib/utils";

type IconType = ComponentType<{ className?: string; "aria-hidden"?: boolean }>;
interface Look {
  label: string;
  icon: IconType;
  color: string;
  spin?: boolean;
}

// Every state has its own icon shape and a text label, so color is never the only signal.
const deploy: Record<DeployStatus, Look> = {
  queued: { label: "Queued", icon: CircleDashed, color: "text-muted-foreground" },
  fetching: { label: "Fetching code", icon: LoaderCircle, color: "text-info", spin: true },
  building: { label: "Building", icon: LoaderCircle, color: "text-info", spin: true },
  releasing: { label: "Releasing", icon: LoaderCircle, color: "text-info", spin: true },
  rolling_out: { label: "Rolling out", icon: LoaderCircle, color: "text-info", spin: true },
  live: { label: "Live", icon: CircleCheck, color: "text-live" },
  replaced: { label: "Replaced", icon: History, color: "text-muted-foreground" },
  failed: { label: "Failed", icon: CircleX, color: "text-destructive" },
  superseded: { label: "Skipped", icon: SkipForward, color: "text-muted-foreground" },
  canceled: { label: "Canceled", icon: Ban, color: "text-muted-foreground" },
};

export const statusLabel = (s: DeployStatus) => deploy[s].label;

export function StatusBadge({ status, className }: { status: DeployStatus; className?: string }) {
  const l = deploy[status];
  const Icon = l.icon;
  return (
    <span className={cn("inline-flex items-center gap-1.5 whitespace-nowrap text-[13px] font-medium", l.color, className)}>
      <Icon className={cn("size-4 shrink-0", l.spin && "spin")} aria-hidden />
      {l.label}
    </span>
  );
}

const svc: Record<ServerService["state"] & string, Look> = {
  running: { label: "Running", icon: CircleCheck, color: "text-live" },
  restarting: { label: "Restarting", icon: RotateCw, color: "text-warn", spin: true },
  exited: { label: "Stopped", icon: Square, color: "text-destructive" },
};

export type ServiceStateValue = ServerService["state"] | "none" | "checking" | "unknown";

export function ServiceState({ state }: { state: ServiceStateValue }) {
  if (state === "checking") {
    return <span className="inline-flex items-center gap-1.5 text-[13px] text-muted-foreground" role="status"><LoaderCircle className="spin size-4" aria-hidden />Checking</span>;
  }
  if (state === "unknown") {
    return <span className="inline-flex items-center gap-1.5 text-[13px] text-muted-foreground"><CircleHelp className="size-4" aria-hidden />Status unknown</span>;
  }
  if (!state || state === "none") {
    return <span className="inline-flex items-center gap-1.5 text-[13px] text-muted-foreground"><CircleDashed className="size-4" aria-hidden />Not running</span>;
  }
  const l = svc[state];
  const Icon = l.icon;
  return (
    <span className={cn("inline-flex items-center gap-1.5 whitespace-nowrap text-[13px] font-medium", l.color)}>
      <Icon className={cn("size-4 shrink-0", l.spin && "spin")} aria-hidden />
      {l.label}
    </span>
  );
}

/** Production is plain foreground, dev is amber with a hatch. Text always names it. */
export function EnvTag({ env, className }: { env: EnvName; className?: string }) {
  return (
    <span
      className={cn(
        "inline-flex items-center rounded-sm border px-1.5 py-px text-xs font-semibold",
        env === "prod" ? "border-foreground/60 text-foreground" : "border-warn/60 bg-warn-bg text-warn",
        className,
      )}
    >
      {env === "prod" ? "Production" : "Dev"}
    </span>
  );
}
