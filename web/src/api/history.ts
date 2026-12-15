// Wire shapes from pkg/api/history.go.
import type { Place } from "../ride/types";
import type { ApiFetch } from "./client";

/** api.HistoryDriver: a past ride's driver, without a rating. */
export interface HistoryDriver {
  name: string;
  car: string;
  color: string;
  plate: string;
}

/** How a past ride ended. */
export type HistoryStatus = "completed" | "cancelled" | "no_driver";

/** Payment state of a past ride; "none" for rides that were never charged. */
export type HistoryPaymentStatus = "pending" | "paid" | "failed" | "none";

/** api.HistoryRide. Cancelled and no-driver rides keep their quoted fare and distance. */
export interface HistoryRide {
  tripId: string;
  status: HistoryStatus;
  pickup: Place;
  dropoff: Place;
  requestedAt: string;
  startedAt?: string;
  endedAt: string;
  durationSeconds: number;
  distanceMeters: number;
  fareCents: number;
  currency: string;
  pricingVersion: string;
  driver?: HistoryDriver;
  paymentStatus: HistoryPaymentStatus;
  providerRef?: string;
}

/** api.HistoryPage; nextCursor is absent on the last page. */
export interface HistoryPage {
  rides: HistoryRide[];
  nextCursor?: string;
}

/** Rides per history page. */
export const HISTORY_PAGE_SIZE = 15;

/** Fetches one page of the rider's past rides, newest first, starting after cursor. */
export function fetchHistoryPage(api: ApiFetch, cursor: string | undefined, signal?: AbortSignal): Promise<HistoryPage> {
  const params = new URLSearchParams({ limit: String(HISTORY_PAGE_SIZE) });
  if (cursor) params.set("cursor", cursor);
  return api<HistoryPage>(`/api/history/rides?${params}`, { signal });
}

/** Fetches one of the rider's past rides; a ride that isn't theirs is a 404 ApiError. */
export function fetchHistoryRide(api: ApiFetch, tripId: string, signal?: AbortSignal): Promise<HistoryRide> {
  return api<HistoryRide>(`/api/history/rides/${encodeURIComponent(tripId)}`, { signal });
}
