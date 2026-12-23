import { useCallback, useState } from "react";
import { backoffMs, useEventStream, type StreamStatus } from "../api/useEventStream";
import type { SSEEvent } from "./sse";
import { isTerminal, type PositionEvent, type RiderView, type TripView } from "./types";

export { backoffMs };
export type { StreamStatus };

/** Rider SSE stream endpoint, behind the gateway. */
export const STREAM_PATH = "/api/query/me/stream";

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
 * Follows the rider's live trip over GET /api/query/me/stream, via
 * useEventStream for the connection plumbing. Every connection's first
 * event is a snapshot that replaces the view; on a drop it keeps the last
 * view and reports `reconnecting`.
 */
export function useRiderStream(): {
  view: RiderView | null;
  status: StreamStatus;
  /** Applies a trip returned by a command (book, cancel, a 409) ahead of the stream. */
  applyTrip: (trip: TripView) => void;
} {
  const [view, setView] = useState<RiderView | null>(null);
  const onEvent = useCallback((ev: SSEEvent) => setView((v) => applyEvent(v, ev)), []);
  const status = useEventStream(STREAM_PATH, onEvent);

  const applyTrip = useCallback((trip: TripView) => setView((v) => mergeTrip(v, trip)), []);
  return { view, status, applyTrip };
}
