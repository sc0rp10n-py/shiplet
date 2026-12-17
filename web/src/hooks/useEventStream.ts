import { useEffect } from "react";
import { queryClient } from "@/lib/queries";

/**
 * One EventSource on /api/events for the whole app. A `change` event means the
 * database changed, so active queries are refetched. Reconnects are quiet:
 * EventSource retries by itself, and if the browser gives up we try again.
 */
export function useEventStream(enabled: boolean) {
  useEffect(() => {
    if (!enabled) return;
    let es: EventSource | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let delay = 1000;
    let stopped = false;
    let first = true;

    const open = () => {
      es = new EventSource("/api/events");
      es.addEventListener("open", () => {
        delay = 1000;
        // Changes may have been missed while disconnected.
        if (!first) void queryClient.invalidateQueries({ refetchType: "active" });
        first = false;
      });
      es.addEventListener("change", () => void queryClient.invalidateQueries({ refetchType: "active" }));
      es.addEventListener("error", () => {
        if (es?.readyState === EventSource.CLOSED && !stopped) {
          es.close();
          retry = setTimeout(open, delay);
          delay = Math.min(delay * 2, 30_000);
        }
      });
    };
    open();
    return () => {
      stopped = true;
      clearTimeout(retry);
      es?.close();
    };
  }, [enabled]);
}
