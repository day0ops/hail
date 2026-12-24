import type { DriverPosition, TripView } from "../../ride/types";

/** A live simulator trip along one street, for tests. */
export function trip(id: string, over: Partial<TripView> = {}): TripView {
  return {
    id,
    riderId: "4f2a91c0-aaaa",
    riderTier: "standard",
    guest: false,
    pickup: { lng: -122.41, lat: 37.78, label: "A" },
    dropoff: { lng: -122.4, lat: 37.78, label: "B" },
    fareCents: 1200,
    currency: "USD",
    pricingVersion: "v1",
    state: "Requested",
    version: 1,
    ...over,
  };
}

/** A driver position, idle unless told otherwise, for tests. */
export function driver(over: Partial<DriverPosition> = {}): DriverPosition {
  return {
    lng: -122.42,
    lat: 37.78,
    heading: 90,
    speed: 0,
    status: "idle",
    tripId: "",
    profile: { name: "Sam", rating: 5, car: "", color: "", plate: "" },
    updatedAt: "",
    ...over,
  };
}
