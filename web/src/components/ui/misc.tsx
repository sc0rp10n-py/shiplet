import { CircleAlert, CircleCheck, Copy, Info, TriangleAlert, Check } from "lucide-react";
import { useState, useSyncExternalStore, type ReactNode } from "react";
import { exactTime, timeAgo } from "@/lib/format";
import { cn } from "@/lib/utils";
import { Button } from "./button";

// One shared clock so every "5 min ago" on screen updates together.
let tick = Date.now();
const clockListeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
function subscribeClock(fn: () => void) {
  clockListeners.add(fn);
  if (!timer) {
    timer = setInterval(() => {
      tick = Date.now();
      clockListeners.forEach((l) => l());
    }, 15_000);
  }
  return () => {
    clockListeners.delete(fn);
    if (clockListeners.size === 0 && timer) {
      clearInterval(timer);
      timer = undefined;
    }
  };
}
export const useNow = () => useSyncExternalStore(subscribeClock, () => tick);

export function Time({ at, className }: { at: string | null | undefined; className?: string }) {
  const now = useNow();
  if (!at) return <span className={className}>never</span>;
  return (
    <time dateTime={at} title={exactTime(at)} className={cn("whitespace-nowrap", className)}>
      {timeAgo(at, now)}
    </time>
  );
}

const tones = {
  info: { cls: "border-info/30 bg-info-bg", icon: Info, color: "text-info" },
  ok: { cls: "border-live/30 bg-live-bg", icon: CircleCheck, color: "text-live" },
  warn: { cls: "border-warn/40 bg-warn-bg", icon: TriangleAlert, color: "text-warn" },
  danger: { cls: "border-danger/40 bg-danger-bg", icon: CircleAlert, color: "text-danger" },
} as const;
export type Tone = keyof typeof tones;

/** Inline message. `danger` and `warn` are announced to screen readers right away. */
export function Notice({
  tone = "info",
  title,
  children,
  action,
  className,
}: {
  tone?: Tone;
  title?: ReactNode;
  children?: ReactNode;
  action?: ReactNode;
  className?: string;
}) {
  const t = tones[tone];
  const Icon = t.icon;
  return (
    <div
      role={tone === "danger" ? "alert" : "status"}
      className={cn("flex flex-wrap items-start gap-x-2.5 gap-y-2 rounded-md border px-3 py-2 text-[13px]", t.cls, className)}
    >
      <Icon className={cn("mt-0.5 size-4 shrink-0", t.color)} aria-hidden />
      <div className="min-w-0 flex-1 basis-56">
        {title && <p className="font-medium">{title}</p>}
        {children && <div className={cn(title && "mt-0.5 text-ink/85")}>{children}</div>}
      </div>
      {action && <div className="ml-auto shrink-0 pl-[26px] sm:pl-0">{action}</div>}
    </div>
  );
}

export const Skeleton = ({ className }: { className?: string }) => <div className={cn("skeleton", className)} aria-hidden />;

export function LoadingRows({ rows = 3, h = "h-14" }: { rows?: number; h?: string }) {
  return (
    <div className="flex flex-col gap-px" role="status" aria-label="Loading">
      {Array.from({ length: rows }, (_, i) => (
        <Skeleton key={i} className={cn(h, "w-full")} />
      ))}
    </div>
  );
}

export function EmptyState({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="rounded-lg border border-dashed border-line-strong px-4 py-8 text-center">
      <p className="font-medium">{title}</p>
      {children && <p className="mx-auto mt-1 max-w-md text-[13px] text-muted">{children}</p>}
      {action && <div className="mt-3 flex justify-center">{action}</div>}
    </div>
  );
}

export function ErrorState({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  return (
    <Notice
      tone="danger"
      title="Could not load this"
      action={onRetry && <Button size="sm" onClick={onRetry}>Try again</Button>}
    >
      {error instanceof Error ? error.message : "Something went wrong."}
    </Notice>
  );
}

export function Panel({ className, children }: { className?: string; children: ReactNode }) {
  return <section className={cn("rounded-lg border border-line bg-surface", className)}>{children}</section>;
}

export function PanelHead({ title, children, id }: { title: ReactNode; children?: ReactNode; id?: string }) {
  return (
    <div className="flex min-h-11 flex-wrap items-center justify-between gap-2 border-b border-line px-3.5 py-2">
      <h2 id={id} className="text-[13px] font-semibold">
        {title}
      </h2>
      {children && <div className="flex items-center gap-2">{children}</div>}
    </div>
  );
}

export function PageHeader({ title, sub, children }: { title: ReactNode; sub?: ReactNode; children?: ReactNode }) {
  return (
    <div className="mb-5 flex flex-wrap items-end justify-between gap-x-4 gap-y-2">
      <div className="min-w-0">
        <h1 className="text-[22px] font-semibold leading-tight">{title}</h1>
        {sub && <p className="mt-0.5 text-[13px] text-muted">{sub}</p>}
      </div>
      {children && <div className="flex flex-wrap items-center gap-2">{children}</div>}
    </div>
  );
}

export function Badge({ children, tone = "neutral", className }: { children: ReactNode; tone?: "neutral" | "warn" | "info" | "danger" | "ok"; className?: string }) {
  const map = {
    neutral: "border-line-strong text-muted",
    warn: "border-warn/50 text-warn bg-warn-bg",
    info: "border-info/40 text-info bg-info-bg",
    danger: "border-danger/50 text-danger bg-danger-bg",
    ok: "border-live/40 text-live bg-live-bg",
  };
  return (
    <span className={cn("inline-flex items-center gap-1 whitespace-nowrap rounded-sm border px-1.5 py-px text-xs font-medium", map[tone], className)}>
      {children}
    </span>
  );
}

export function CopyButton({ text, label = "Copy", className }: { text: string | (() => string); label?: string; className?: string }) {
  const [done, setDone] = useState(false);
  return (
    <Button
      size="sm"
      className={className}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(typeof text === "function" ? text() : text);
          setDone(true);
          setTimeout(() => setDone(false), 1800);
        } catch {
          // clipboard blocked: nothing useful to do
        }
      }}
    >
      {done ? <Check aria-hidden /> : <Copy aria-hidden />}
      <span aria-live="polite">{done ? "Copied" : label}</span>
    </Button>
  );
}

export function CodeBlock({ children, className }: { children: string; className?: string }) {
  return (
    <pre className={cn("max-h-96 overflow-auto rounded-md border border-line bg-subtle p-3 text-xs leading-relaxed", className)}>
      <code>{children}</code>
    </pre>
  );
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className="rounded-sm border border-line-strong bg-subtle px-1 text-[11px]">{children}</kbd>;
}

export const ExternalLink = ({ href, children, className }: { href: string; children: ReactNode; className?: string }) => (
  <a href={href} target="_blank" rel="noreferrer noopener" className={cn("text-accent underline underline-offset-2 hover:no-underline", className)}>
    {children}
  </a>
);
