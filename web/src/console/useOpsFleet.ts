import { useCallback, useState } from "react";
import { useEventStream, type SSEEvent, type StreamStatus } from "../api/useEventStream";
import { isTerminal, type DriverPosition, type PositionEvent, type TripView } from "../ride/types";

const FLEET_PATH = "/api/query/ops/stream";

/** projection.OpsView: the ops console snapshot. */
interface OpsSnapshot {
  trips: TripView[];
  drivers: Record<string, DriverPosition>;
}

/** The live trips and drivers, by ID. */
export interface FleetState {
  trips: Map<string, TripView>;
  drivers: Map<string, DriverPosition>;
  /** Snapshots received so far. A trip gone while this stays the same has ended; across a change it may just be missing. */
  snapshots: number;
}

const EMPTY: FleetState = { trips: new Map(), drivers: new Map(), snapshots: 0 };

function applyFleetEvent(state: FleetState, ev: SSEEvent): FleetState {
  switch (ev.event) {
    case "snapshot": {
      const snap = JSON.parse(ev.data) as OpsSnapshot;
      return {
        trips: new Map(snap.trips.map((t) => [t.id, t])),
        drivers: new Map(Object.entries(snap.drivers)),
        snapshots: state.snapshots + 1,
      };
    }
    case "trip": {
      const trip = JSON.parse(ev.data) as TripView;
      const trips = new Map(state.trips);
      if (isTerminal(trip.state)) trips.delete(trip.id);
      else trips.set(trip.id, trip);
      return { ...state, trips };
    }
    case "position": {
      const pos = JSON.parse(ev.data) as PositionEvent;
      const drivers = new Map(state.drivers);
      if (pos.removed) drivers.delete(pos.driverId);
      else if (pos.position) drivers.set(pos.driverId, pos.position);
      return { ...state, drivers };
    }
    default:
      return state;
  }
}

/**
 * Follows every live trip and driver over GET /api/query/ops/stream. Each
 * connection's snapshot replaces both maps wholesale; a trip that reaches a
 * terminal state is dropped, and a removed driver position is deleted.
 */
export function useOpsFleet(): FleetState & { status: StreamStatus } {
  const [state, setState] = useState<FleetState>(EMPTY);
  const onEvent = useCallback((ev: SSEEvent) => setState((s) => applyFleetEvent(s, ev)), []);
  const status = useEventStream(FLEET_PATH, onEvent);
  return { ...state, status };
}
