/**
 * Holds log lines for the viewer. Text arrives in chunks that can end in the
 * middle of a line, may be repeated after a reconnect, and may use carriage
 * returns for progress bars. The oldest lines are dropped past `max`.
 */
export class LogBuffer {
  private lines: string[] = [];
  private partial = "";
  private lastOffset = 0;
  private dropped = 0;
  private listeners = new Set<() => void>();
  private snapshot = { count: 0, version: 0 };
  readonly max: number;

  constructor(max = 50_000) {
    this.max = max;
  }

  /** Adds a chunk. `offset` is the byte position after the chunk; a chunk at or before the last seen offset is ignored. Returns false when ignored. */
  append(text: string, offset?: number): boolean {
    if (offset !== undefined) {
      if (offset <= this.lastOffset) return false;
      this.lastOffset = offset;
    }
    const parts = (this.partial + text).split("\n");
    this.partial = parts.pop() ?? "";
    for (const p of parts) this.lines.push(collapseCR(p));
    if (this.lines.length > this.max) {
      const extra = this.lines.length - this.max;
      this.lines.splice(0, extra);
      this.dropped += extra;
    }
    this.bump();
    return true;
  }

  /** Complete lines plus the unfinished last line, if any. */
  get count(): number {
    return this.lines.length + (this.partial ? 1 : 0);
  }

  line(i: number): string {
    return i < this.lines.length ? this.lines[i]! : collapseCR(this.partial);
  }

  get droppedLines(): number {
    return this.dropped;
  }
  get offset(): number {
    return this.lastOffset;
  }

  text(): string {
    return this.lines.concat(this.partial ? [collapseCR(this.partial)] : []).join("\n");
  }

  clear() {
    this.lines = [];
    this.partial = "";
    this.lastOffset = 0;
    this.dropped = 0;
    this.bump();
  }

  // useSyncExternalStore API
  subscribe = (fn: () => void) => {
    this.listeners.add(fn);
    return () => void this.listeners.delete(fn);
  };
  getSnapshot = () => this.snapshot;

  private bump() {
    this.snapshot = { count: this.count, version: this.snapshot.version + 1 };
    this.listeners.forEach((fn) => fn());
  }
}

/** A progress bar rewrites its line with \r; show only the last version. */
function collapseCR(s: string): string {
  const i = s.lastIndexOf("\r");
  if (i < 0) return s;
  const tail = s.slice(i + 1);
  return tail === "" ? s.slice(0, i).split("\r").pop() ?? "" : tail;
}
