import { useCallback, useEffect, useState } from "react";
import { toApiError } from "../api/client";
import { useAuth } from "../auth/AuthProvider";
import { initialSSEState, parseSSE, type SSEEvent } from "./sse";
import { isTerminal, type PositionEvent, type RiderView, type TripView } from "./types";

/** Rider SSE stream endpoint, behind the gateway. */
export const STREAM_PATH = "/api/query/me/stream";

/** Reconnect delays: 1, 2, 4, then 8 s for every later attempt. */
export function backoffMs(attempt: number): number {
  return Math.min(1000 * 2 ** attempt, 8000);
}

// The server heartbeats every 15 s; this much silence means a dead connection.
const STALL_MS = 40_000;

/**
 * Folds a trip into the view. A different trip replaces the view; for the
 * same trip an older version is ignored, so a late POST response never
 * rewinds what the stream already delivered.
 */
export function mergeTrip(view: RiderView | null, trip: TripView): RiderView {
  const current = view?.trip;
  if (!current || current.id !== trip.id) return { trip };
  if (trip.version < current.version) return view;
  const merged = { ...current, ...trip };
  return { trip: merged, driver: isTerminal(merged.state) ? undefined : view.driver };
}

/** Applies one stream event; a snapshot replaces everything. */
export function applyEvent(view: RiderView | null, ev: SSEEvent): RiderView | null {
  switch (ev.event) {
    case "snapshot": {
      const snap = JSON.parse(ev.data) as RiderView;
      return { trip: snap.trip ?? null, driver: snap.driver };
    }
    case "trip":
      return mergeTrip(view, JSON.parse(ev.data) as TripView);
    case "position": {
      const pos = JSON.parse(ev.data) as PositionEvent;
      const trip = view?.trip;
      if (!trip || trip.driverId !== pos.driverId || isTerminal(trip.state)) return view;
      return { trip, driver: pos.removed ? undefined : (pos.position ?? view.driver) };
    }
    default:
      return view;
  }
}

/**
 * connecting: no snapshot yet. live: streaming. reconnecting: down, showing
 * the last state. unavailable: no snapshot after UNAVAILABLE_AFTER failed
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

/**
 * Follows the rider's live trip over GET /api/query/me/stream with fetch, so
 * the bearer token can be sent. Every connection's first event is a snapshot
 * that replaces the view. On a drop it keeps the last view, reports
 * `reconnecting` and retries with capped backoff, fetching a fresh token per
 * connect and forcing a renewal after a 401.
 */
export function useRiderStream(): {
  view: RiderView | null;
  status: StreamStatus;
  /** Applies a trip returned by a command (book, cancel, a 409) ahead of the stream. */
  applyTrip: (trip: TripView) => void;
} {
  const { accessToken } = useAuth();
  const [view, setView] = useState<RiderView | null>(null);
  const [status, setStatus] = useState<StreamStatus>("connecting");

  useEffect(() => {
    const abort = new AbortController();
    const { signal } = abort;
    let attempt = 0;
    // Until the first snapshot there is no state to show while reconnecting.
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
        const res = await fetch(STREAM_PATH, {
          headers: { Authorization: `Bearer ${token}`, Accept: "text/event-stream" },
          cache: "no-store",
          signal: conn.signal,
        });
        if (res.status === 401) return "unauthorized";
        if (!res.ok || !res.body) throw await toApiError(res);

        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let state = initialSSEState;
        // Deltas before this connection's snapshot would land on the previous connection's view.
        let synced = false;
        for (;;) {
          const { done, value } = await reader.read();
          if (done) return "ended";
          arm();
          const parsed = parseSSE(decoder.decode(value, { stream: true }), state);
          state = parsed.state;
          for (const ev of parsed.events) {
            if (ev.event === "snapshot") {
              synced = true;
              everLive = true;
              attempt = 0;
              setStatus("live");
            } else if (!synced) {
              continue;
            }
            setView((v) => applyEvent(v, ev));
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
          console.warn("ride stream:", err);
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
  }, [accessToken]);

  const applyTrip = useCallback((trip: TripView) => setView((v) => mergeTrip(v, trip)), []);
  return { view, status, applyTrip };
}
