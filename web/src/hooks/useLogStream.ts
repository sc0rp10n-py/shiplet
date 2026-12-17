import { useEffect, useMemo, useReducer, useRef, useState } from "react";
import { LogBuffer } from "@/lib/logbuffer";

export type StreamState = "connecting" | "live" | "reconnecting" | "ended";

interface Options<D> {
  url: string | null;
  /** Events that carry log text. `log` is the contract; plain `message` events are accepted too. */
  onDone?: (data: D) => void;
  max?: number;
}

function textOf(data: string): { text: string; offset?: number } {
  try {
    const j = JSON.parse(data) as { text?: unknown; offset?: unknown };
    if (j && typeof j === "object" && typeof j.text === "string") {
      return { text: j.text, offset: typeof j.offset === "number" ? j.offset : undefined };
    }
  } catch {
    // not JSON: plain text line
  }
  return { text: data.endsWith("\n") ? data : data + "\n" };
}

/**
 * Streams server-sent log events into a LogBuffer. A `done` event ends the
 * stream. The browser reconnects by itself and sends Last-Event-ID; if it
 * gives up, we start over from an empty buffer.
 */
export function useLogStream<D = unknown>({ url, onDone, max }: Options<D>) {
  const buffer = useMemo(() => new LogBuffer(max), [url, max]); // eslint-disable-line react-hooks/exhaustive-deps
  const [tagged, setTagged] = useState<{ url: string | null; state: StreamState }>({ url, state: "connecting" });
  const state: StreamState = tagged.url === url ? tagged.state : "connecting";
  const done = useRef(onDone);
  useEffect(() => {
    done.current = onDone;
  });

  useEffect(() => {
    if (!url) return;
    let es: EventSource | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let finished = false;
    let delay = 1000;
    const setState = (state: StreamState) => setTagged({ url, state });

    const open = () => {
      es = new EventSource(url);
      es.addEventListener("open", () => {
        delay = 1000;
        setState("live");
      });
      const onLog = (e: MessageEvent<string>) => {
        const { text, offset } = textOf(e.data);
        buffer.append(text, offset);
      };
      es.addEventListener("log", onLog as EventListener);
      es.addEventListener("message", onLog as EventListener);
      es.addEventListener("done", (e) => {
        finished = true;
        es?.close();
        setState("ended");
        try {
          done.current?.(JSON.parse((e as MessageEvent<string>).data) as D);
        } catch {
          done.current?.(undefined as D);
        }
      });
      es.addEventListener("error", () => {
        if (finished) return;
        setState("reconnecting");
        if (es?.readyState === EventSource.CLOSED) {
          es.close();
          retry = setTimeout(() => {
            buffer.clear();
            open();
          }, delay);
          delay = Math.min(delay * 2, 15_000);
        }
      });
    };
    open();
    return () => {
      finished = true;
      clearTimeout(retry);
      es?.close();
    };
  }, [url, buffer]);

  return { buffer, state };
}

/** Re-renders at most once per animation frame while the buffer changes. */
export function useBufferVersion(buffer: LogBuffer): number {
  const [version, bump] = useReducer((n: number) => n + 1, 0);
  useEffect(() => {
    let raf = 0;
    const off = buffer.subscribe(() => {
      if (!raf) {
        raf = requestAnimationFrame(() => {
          raf = 0;
          bump();
        });
      }
    });
    bump();
    return () => {
      off();
      cancelAnimationFrame(raf);
    };
  }, [buffer]);
  return version;
}
