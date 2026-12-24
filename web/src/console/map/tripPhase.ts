import { isTerminal, type DriverPosition, type TripView } from "../../ride/types";

/** How far along a trip is, as the console map draws it. */
export type TripPhase = "searching" | "enroute" | "ontrip" | "done";

/**
 * The phase to draw a trip in. Positions and trip events travel separately,
 * so a car already reporting this trip's ride counts as picked up.
 */
export function tripPhase(trip: TripView, driver?: DriverPosition): TripPhase {
  if (isTerminal(trip.state)) return "done";
  if (trip.state === "Requested") return "searching";
  const riding = driver?.status === "ontrip" && driver.tripId === trip.id;
  return trip.state === "InProgress" || riding ? "ontrip" : "enroute";
}

/** The trip's driver, once its position belongs to the trip rather than to the cruising before it. */
export function tripDriver(trip: TripView, drivers: ReadonlyMap<string, DriverPosition>): DriverPosition | undefined {
  const driver = trip.driverId ? drivers.get(trip.driverId) : undefined;
  return driver?.tripId === trip.id ? driver : undefined;
}
