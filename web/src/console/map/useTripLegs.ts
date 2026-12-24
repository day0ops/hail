import { useQueries } from "@tanstack/react-query";
import type { LineString } from "geojson";
import { useApi } from "../../api/ApiScope";
import type { ApiFetch } from "../../api/client";
import type { LngLat } from "../../map/interpolate";
import { fetchRoute, NoRouteError } from "../../map/route";
import type { DriverPosition, TripView } from "../../ride/types";
import { tripDriver, tripPhase } from "./tripPhase";

/** Road geometry of a trip's legs; a leg is absent until its route loads, and for good if it fails. */
export interface TripLegs {
  /** Car to pickup, from where the car started driving there. */
  approach?: LineString;
  /** Pickup to drop-off for a guest still waiting for the car. */
  preview?: LineString;
  /** Pickup to drop-off while the rider is in the car. */
  onTrip?: LineString;
}

interface LegRequest {
  tripId: string;
  drawnAs: keyof TripLegs;
  from: LngLat;
  to: LngLat;
}

function legRequests(trip: TripView, drivers: ReadonlyMap<string, DriverPosition>): LegRequest[] {
  const driver = tripDriver(trip, drivers);
  const ride = { tripId: trip.id, from: trip.pickup, to: trip.dropoff };
  switch (tripPhase(trip, driver)) {
    case "enroute":
      return [
        ...(driver ? [{ tripId: trip.id, drawnAs: "approach" as const, from: driver, to: trip.pickup }] : []),
        ...(trip.guest ? [{ ...ride, drawnAs: "preview" as const }] : []),
      ];
    case "ontrip":
      return [{ ...ride, drawnAs: "onTrip" }];
    default:
      return [];
  }
}

async function loadLeg(api: ApiFetch, { from, to }: LegRequest, signal: AbortSignal): Promise<LineString> {
  try {
    return (await fetchRoute(api, from, to, signal)).geometry;
  } catch (err) {
    if (!signal.aborted) console.warn("fleet leg:", err);
    throw err;
  }
}

/**
 * Fetches the road route of every leg the map draws, by trip ID. Each leg is
 * asked for once, retried once unless there is no route, and aborted when its
 * trip moves on.
 */
export function useTripLegs(
  trips: ReadonlyMap<string, TripView>,
  drivers: ReadonlyMap<string, DriverPosition>,
): Map<string, TripLegs> {
  const api = useApi();
  const requests = [...trips.values()].flatMap((t) => legRequests(t, drivers));
  const results = useQueries({
    queries: requests.map((leg) => ({
      // Without the car's position, so a moving car does not ask again. A guest's preview and ride are the same road.
      queryKey: ["fleet-leg", leg.tripId, leg.drawnAs === "approach" ? "approach" : "ride"],
      queryFn: ({ signal }: { signal: AbortSignal }) => loadLeg(api, leg, signal),
      retry: (failures: number, err: Error) => failures < 1 && !(err instanceof NoRouteError),
      gcTime: 0,
    })),
  });

  const legs = new Map<string, TripLegs>();
  requests.forEach(({ tripId, drawnAs }, i) => {
    const line = results[i]?.data;
    if (line) legs.set(tripId, { ...legs.get(tripId), [drawnAs]: line });
  });
  return legs;
}
