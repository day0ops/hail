import type { HistoryRide } from "../api/history";

/** A completed past ride for tests; overrides replace any field. */
export function historyRide(overrides: Partial<HistoryRide> = {}): HistoryRide {
  return {
    tripId: "t1",
    status: "completed",
    pickup: { lat: 37.7955, lng: -122.3934, label: "Ferry Building" },
    dropoff: { lat: 37.7685, lng: -122.4807, label: "Golden Gate Park" },
    requestedAt: "2025-12-09T02:42:00Z",
    startedAt: "2025-12-09T02:48:00Z",
    endedAt: "2025-12-09T03:02:00Z",
    durationSeconds: 14 * 60,
    distanceMeters: 5150,
    fareCents: 1804,
    currency: "USD",
    pricingVersion: "v2",
    driver: { name: "Ava Thompson", car: "Toyota Prius", color: "Silver", plate: "8ABC123" },
    paymentStatus: "paid",
    providerRef: "pay_1",
    ...overrides,
  };
}

/** A JSON response as apiFetch expects it. */
export function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}
