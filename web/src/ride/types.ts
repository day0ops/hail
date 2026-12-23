// Wire shapes from pkg/events/types.go, pkg/api, pkg/sim/position.go and
// services/query-service/internal/projection/projection.go.

/** events.Place: a named point. */
export interface Place {
  lat: number;
  lng: number;
  label: string;
}

/** events.DriverProfile. */
export interface DriverProfile {
  name: string;
  rating: number;
  car: string;
  color: string;
  plate: string;
}

/** api.TripState. */
export type TripState =
  | "Requested"
  | "DriverAssigned"
  | "DriverArrived"
  | "InProgress"
  | "Completed"
  | "Cancelled"
  | "NoDriverFound";

/** projection.Payment* values. */
export type PaymentStatus = "pending" | "captured" | "failed";

/** projection.TripView; trip-service's trip JSON has the same fields minus paymentStatus. */
export interface TripView {
  id: string;
  riderId: string;
  riderTier: string;
  guest: boolean;
  pickup: Place;
  dropoff: Place;
  fareCents: number;
  currency: string;
  pricingVersion: string;
  driverId?: string;
  driver?: DriverProfile;
  etaSeconds?: number;
  state: TripState;
  version: number;
  requestedAt?: string;
  assignedAt?: string;
  startedAt?: string;
  endedAt?: string;
  paymentStatus?: PaymentStatus;
}

/** sim.DriverPosition; speed is in m/s and heading in degrees clockwise from north. */
export interface DriverPosition {
  lat: number;
  lng: number;
  heading: number;
  speed: number;
  status: "idle" | "enroute" | "ontrip";
  tripId: string;
  profile: DriverProfile;
  updatedAt: string;
}

/** projection.RiderView: the rider's latest trip and, while it is live, its driver. */
export interface RiderView {
  trip: TripView | null;
  driver?: DriverPosition;
}

/** The query-service `position` SSE event. */
export interface PositionEvent {
  driverId: string;
  position?: DriverPosition;
  removed?: boolean;
}

/** api.QuoteResponse. */
export interface Quote {
  quoteToken: string;
  fareCents: number;
  currency: string;
  pricingVersion: string;
  expiresAt: string;
  /** The quote's lifetime from when the response was sent. */
  expiresInSeconds: number;
  /** Estimated seconds to pickup, when a nearby driver is known. */
  pickupEtaSeconds?: number;
}

/** gazetteer.Entry from the places service. */
export interface PlaceResult {
  label: string;
  kind: string;
  category: string;
  lat: number;
  lng: number;
}

const TERMINAL: ReadonlySet<TripState> = new Set(["Completed", "Cancelled", "NoDriverFound"]);

/** Mirrors api.TripState.Terminal. */
export function isTerminal(state: TripState): boolean {
  return TERMINAL.has(state);
}

const CANCELLABLE: ReadonlySet<TripState> = new Set(["Requested", "DriverAssigned", "DriverArrived"]);

/** Whether the rider can still cancel: until the driver starts the ride. */
export function isCancellable(state: TripState): boolean {
  return CANCELLABLE.has(state);
}
