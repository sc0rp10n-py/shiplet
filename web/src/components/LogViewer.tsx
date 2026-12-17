import { ArrowDownToLine } from "lucide-react";
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { CopyButton } from "@/components/ui/misc";
import { useBufferVersion, type StreamState } from "@/hooks/useLogStream";
import { parseAnsi } from "@/lib/ansi";
import type { LogBuffer } from "@/lib/logbuffer";
import { cn } from "@/lib/utils";

const LINE_H = 18;
const OVERSCAN = 20;
const BOTTOM_SLACK = 24;

const streamText: Record<StreamState, string> = {
  connecting: "Connecting",
  live: "Streaming",
  reconnecting: "Reconnecting",
  ended: "Finished",
};

/**
 * Windowed log view: only the lines on screen are in the DOM, so tens of
 * thousands of lines stay smooth. It follows new output until the reader
 * scrolls up, and the jump button brings it back.
 */
export function LogViewer({
  buffer,
  state,
  label,
  className,
  emptyText = "Waiting for output.",
}: {
  buffer: LogBuffer;
  state: StreamState;
  label: string;
  className?: string;
  emptyText?: string;
}) {
  useBufferVersion(buffer);
  const box = useRef<HTMLDivElement>(null);
  const [follow, setFollow] = useState(true);
  const followRef = useRef(true);
  const [range, setRange] = useState({ top: 0, height: 480 });
  const count = buffer.count;

  const measure = useCallback(() => {
    const el = box.current;
    if (el) setRange((r) => (r.top === el.scrollTop && r.height === el.clientHeight ? r : { top: el.scrollTop, height: el.clientHeight }));
  }, []);

  const setFollowBoth = (v: boolean) => {
    followRef.current = v;
    setFollow(v);
  };

  // Stick to the end while following.
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    if (followRef.current) el.scrollTop = el.scrollHeight;
    measure();
  }, [count, measure]);

  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [measure]);

  const onScroll = () => {
    const el = box.current;
    if (!el) return;
    const atEnd = el.scrollHeight - el.scrollTop - el.clientHeight < BOTTOM_SLACK;
    if (atEnd !== followRef.current) setFollowBoth(atEnd);
    measure();
  };

  const jump = () => {
    const el = box.current;
    if (el) el.scrollTop = el.scrollHeight;
    setFollowBoth(true);
  };

  const first = Math.max(0, Math.floor(range.top / LINE_H) - OVERSCAN);
  const last = Math.min(count, Math.ceil((range.top + range.height) / LINE_H) + OVERSCAN);
  const rows = [];
  for (let i = first; i < last; i++) {
    rows.push(
      <div key={i} className="log-line" style={{ position: "absolute", top: i * LINE_H, left: 0 }}>
        {parseAnsi(buffer.line(i)).map((s, j) => (s.cls ? <span key={j} className={s.cls}>{s.text}</span> : s.text))}
      </div>,
    );
  }

  return (
    <div className={cn("flex min-h-0 flex-col overflow-hidden rounded-lg border border-line", className)}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-surface px-3 py-1.5 text-xs text-muted">
        <span role="status" aria-live="polite" className="font-medium text-ink">
          {streamText[state]}
        </span>
        <span>{count.toLocaleString()} lines</span>
        {buffer.droppedLines > 0 && <span>First {buffer.droppedLines.toLocaleString()} lines hidden</span>}
        <span className="ml-auto flex items-center gap-2">
          {!follow && (
            <Button size="sm" variant="primary" onClick={jump}>
              <ArrowDownToLine aria-hidden /> Jump to end
            </Button>
          )}
          <CopyButton text={() => buffer.text()} label="Copy log" />
        </span>
      </div>
      <div
        ref={box}
        onScroll={onScroll}
        role="log"
        aria-label={label}
        aria-live="off"
        tabIndex={0}
        className="log relative min-h-0 flex-1 overflow-auto"
      >
        {count === 0 ? (
          <p className="px-3 py-2 text-muted">{emptyText}</p>
        ) : (
          <div style={{ height: count * LINE_H, position: "relative", minWidth: "100%" }}>{rows}</div>
        )}
      </div>
      {!follow && (
        <p className="border-t border-line bg-surface px-3 py-1 text-xs text-muted">Paused at your position. New output keeps arriving below.</p>
      )}
    </div>
  );
}
