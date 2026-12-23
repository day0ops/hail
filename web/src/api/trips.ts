import { isCancellable, type RiderView, type TripView } from "../ride/types";
import type { ApiFetch } from "./client";

/**
 * Cancels a ride and returns it as it now is. A ride that can no longer be
 * cancelled is a 409 ApiError with the ride in its body. The request outlives
 * the page, since Leave navigates away soon after.
 */
export function cancelRide(api: ApiFetch, tripId: string): Promise<TripView> {
  return api<TripView>(`/api/trips/rides/${encodeURIComponent(tripId)}/cancel`, { method: "POST", keepalive: true });
}

/** Cancels the rider's current ride, if they have one that can still be cancelled. */
export async function cancelCurrentRide(api: ApiFetch): Promise<void> {
  const { trip } = await api<RiderView>("/api/query/me/trip");
  if (trip && isCancellable(trip.state)) await cancelRide(api, trip.id);
}
