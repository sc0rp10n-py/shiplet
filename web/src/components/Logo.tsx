export function Logo({ className }: { className?: string }) {
  return (
    <span className={`inline-flex items-center gap-2 font-semibold tracking-tight ${className ?? ""}`}>
      <svg viewBox="0 0 20 20" className="size-5" aria-hidden>
        <path d="M10 2.5v10M10 2.5l5.5 10H10z" fill="var(--foreground)" stroke="var(--foreground)" strokeWidth="1.2" strokeLinejoin="round" />
        <path d="M3 15h14l-2.4 3H5.4z" fill="var(--muted-foreground)" />
      </svg>
      Shiplet
    </span>
  );
}
