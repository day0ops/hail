import { useEffect, useRef, useState } from "react";
import { useAuth } from "../auth/AuthProvider";
import { initialSSEState, parseSSE, type SSEEvent } from "../ride/sse";
import { toApiError } from "./client";

export type { SSEEvent };

/** Reconnect delays: 1, 2, 4, then 8 s for every later attempt. */
export function backoffMs(attempt: number): number {
  return Math.min(1000 * 2 ** attempt, 8000);
}

// The server heartbeats every 15 s; this much silence means a dead connection.
export const STALL_MS = 40_000;

/**
 * connecting: not live yet. live: streaming. reconnecting: down, showing the
 * last state. unavailable: no live connection after UNAVAILABLE_AFTER failed
 * attempts; it keeps retrying.
 */
export type StreamStatus = "connecting" | "live" | "reconnecting" | "unavailable";

/** Failed first-connect attempts before the stream reports itself unavailable. */
export const UNAVAILABLE_AFTER = 3;

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const onAbort = () => {
      clearTimeout(id);
      resolve();
    };
    const id = setTimeout(() => {
      signal.removeEventListener("abort", onAbort);
      resolve();
    }, ms);
    signal.addEventListener("abort", onAbort, { once: true });
  });
}

export interface EventStreamOptions {
  /**
   * Whether a connection's first event must be literally named "snapshot"
   * before any event dispatches, and before the stream reports "live".
   * Defaults to true. A stream with no snapshot at all (the ops feed) would
   * never dispatch anything under that rule, so it passes false: the
   * connection itself marks the stream live, and every event dispatches.
   */
  requiresSnapshot?: boolean;
}

/**
 * Follows an SSE endpoint over fetch, so a bearer token can be sent. Every
 * connection fetches a fresh token, retries on a drop with capped backoff,
 * and forces a token renewal after a 401. With requiresSnapshot (the
 * default), deltas before a connection's own "snapshot" event are dropped,
 * since they would land on the previous connection's state; that event is
 * also what marks the stream live. Otherwise the stream is live as soon as
 * it connects, and every event dispatches.
 */
export function useEventStream(path: string, onEvent: (ev: SSEEvent) => void, opts: EventStreamOptions = {}): StreamStatus {
  const requiresSnapshot = opts.requiresSnapshot ?? true;
  const { accessToken } = useAuth();
  const [status, setStatus] = useState<StreamStatus>("connecting");

  // The connection effect below must not restart every time the caller
  // passes a fresh closure; only the latest one is ever called.
  const onEventRef = useRef(onEvent);
  useEffect(() => {
    onEventRef.current = onEvent;
  }, [onEvent]);

  useEffect(() => {
    const abort = new AbortController();
    const { signal } = abort;
    let attempt = 0;
    // Until the stream is live there is no state to show while reconnecting.
    let everLive = false;
    let failures = 0;

    const connect = async (refresh: boolean): Promise<"unauthorized" | "ended"> => {
      const token = await accessToken(refresh ? { refresh: true } : undefined);
      // Unmounted while the token was pending: a listener on an aborted signal never fires.
      signal.throwIfAborted();
      const conn = new AbortController();
      const stop = () => conn.abort();
      signal.addEventListener("abort", stop, { once: true });
      let stall: ReturnType<typeof setTimeout> | undefined;
      const arm = () => {
        clearTimeout(stall);
        stall = setTimeout(stop, STALL_MS);
      };
      try {
        arm();
        const res = await fetch(path, {
          headers: { Authorization: `Bearer ${token}`, Accept: "text/event-stream" },
          cache: "no-store",
          signal: conn.signal,
        });
        if (res.status === 401) return "unauthorized";
        if (!res.ok || !res.body) throw await toApiError(res);

        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let state = initialSSEState;
        let synced = !requiresSnapshot;
        if (!requiresSnapshot) {
          everLive = true;
          attempt = 0;
          setStatus("live");
        }
        for (;;) {
          const { done, value } = await reader.read();
          if (done) return "ended";
          arm();
          const parsed = parseSSE(decoder.decode(value, { stream: true }), state);
          state = parsed.state;
          for (const ev of parsed.events) {
            if (requiresSnapshot && ev.event === "snapshot") {
              synced = true;
              everLive = true;
              attempt = 0;
              setStatus("live");
            } else if (!synced) {
              continue;
            }
            onEventRef.current(ev);
          }
        }
      } finally {
        clearTimeout(stall);
        signal.removeEventListener("abort", stop);
        // Releases the response on every exit, including a 401 whose body was never read.
        conn.abort();
      }
    };

    void (async () => {
      let refresh = false;
      while (!signal.aborted) {
        let outcome: "unauthorized" | "ended" | "failed";
        try {
          outcome = await connect(refresh);
        } catch (err) {
          if (signal.aborted) return;
          console.warn("event stream:", err);
          outcome = "failed";
        }
        if (signal.aborted) return;
        failures += 1;
        setStatus(everLive || failures < UNAVAILABLE_AFTER ? "reconnecting" : "unavailable");
        // The first 401 retries at once with a renewed token; a repeat backs off.
        const retryNow = outcome === "unauthorized" && !refresh;
        refresh = outcome === "unauthorized";
        if (!retryNow) await sleep(backoffMs(attempt++), signal);
      }
    })();

    return () => abort.abort();
  }, [path, accessToken, requiresSnapshot]);

  return status;
}
