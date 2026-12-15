import { isTerminal, type RiderView, type TripState } from "./types";

/** Which panel the ride screen shows. */
export type Stage =
  | "plan"
  | "quote"
  | "matching"
  | "arriving"
  | "arrived"
  | "inTrip"
  | "completed"
  | "noDriver"
  | "cancelled";

/** Client-only booking state that the trip stream does not know about. */
export interface LocalState {
  /** The step shown while no trip is being followed. */
  draft: "plan" | "quote";
  /** Trip this tab booked or saw live; its terminal state stays on screen until dismissed. */
  followedTripId?: string;
  /** Terminal trip the rider has moved on from (Book again, Try again). */
  dismissedTripId?: string;
}

const STAGE: Record<TripState, Stage> = {
  Requested: "matching",
  DriverAssigned: "arriving",
  DriverArrived: "arrived",
  InProgress: "inTrip",
  Completed: "completed",
  Cancelled: "cancelled",
  NoDriverFound: "noDriver",
};

/**
 * Derives the stage from the streamed trip plus local state. A live trip
 * always wins, so a reload or a second tab picks it up. A terminal trip is
 * shown only if this tab followed it and the rider has not dismissed it, so
 * an old ride never greets a fresh visit and a reset stream returns to Plan.
 */
export function deriveStage(view: RiderView | null, local: LocalState): Stage {
  const trip = view?.trip;
  if (trip && !isTerminal(trip.state)) return STAGE[trip.state];
  if (trip && trip.id === local.followedTripId && trip.id !== local.dismissedTripId) return STAGE[trip.state];
  return local.draft;
}
