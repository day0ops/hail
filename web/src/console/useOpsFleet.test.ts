import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DriverPosition, TripView } from "../ride/types";
import { useOpsFleet } from "./useOpsFleet";

const accessToken = vi.fn<(opts?: { refresh?: boolean }) => Promise<string>>();
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ accessToken }) }));

const fetchMock = vi.fn<typeof fetch>();

function trip(id: string, state: TripView["state"]): TripView {
  return {
    id,
    riderId: "r1",
    riderTier: "standard",
    guest: false,
    pickup: { lat: 1, lng: 2, label: "A" },
    dropoff: { lat: 3, lng: 4, label: "B" },
    fareCents: 1200,
    currency: "USD",
    pricingVersion: "v1",
    state,
    version: 1,
  };
}

function driverPos(lat: number): DriverPosition {
  return { lat, lng: 0, heading: 0, speed: 0, status: "idle", tripId: "", profile: { name: "", rating: 5, car: "", color: "", plate: "" }, updatedAt: "" };
}

function sseResponse() {
  let ctrl!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({ start: (c) => void (ctrl = c) });
  const enc = new TextEncoder();
  return {
    res: new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
    send: (event: string, data: unknown) => ctrl.enqueue(enc.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)),
    close: () => ctrl.close(),
  };
}

const flush = () => act(() => vi.advanceTimersByTimeAsync(0));

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("fetch", fetchMock);
  vi.spyOn(console, "warn").mockImplementation(() => {});
  let n = 0;
  accessToken.mockImplementation(() => Promise.resolve(`tok-${++n}`));
});

afterEach(() => {
  fetchMock.mockReset();
  accessToken.mockReset();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("useOpsFleet", () => {
  it("replaces stale cars with a fresh reconnect snapshot", async () => {
    const first = sseResponse();
    const second = sseResponse();
    fetchMock.mockResolvedValueOnce(first.res).mockResolvedValueOnce(second.res);
    const { result, unmount } = renderHook(() => useOpsFleet());
    await flush();

    first.send("snapshot", { trips: [trip("t1", "Requested")], drivers: { d1: driverPos(1) } });
    await flush();
    expect(result.current.status).toBe("live");
    expect(result.current.trips.get("t1")?.state).toBe("Requested");
    expect(result.current.drivers.get("d1")?.lat).toBe(1);
    expect(result.current.snapshots).toBe(1);

    first.close();
    await flush();
    await act(() => vi.advanceTimersByTimeAsync(1000));

    second.send("snapshot", { trips: [trip("t2", "Requested")], drivers: { d2: driverPos(2) } });
    await flush();
    expect(result.current.trips.has("t1")).toBe(false);
    expect(result.current.drivers.has("d1")).toBe(false);
    expect(result.current.trips.get("t2")?.state).toBe("Requested");
    expect(result.current.drivers.get("d2")?.lat).toBe(2);
    expect(result.current.snapshots).toBe(2);
    unmount();
  });

  it("adds and updates trips and cars between snapshots", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFleet());
    await flush();
    s.send("snapshot", { trips: [trip("t1", "Requested")], drivers: { d1: driverPos(1) } });
    await flush();

    s.send("trip", trip("t1", "DriverAssigned"));
    s.send("trip", trip("t2", "Requested"));
    s.send("position", { driverId: "d1", position: driverPos(1.5) });
    s.send("position", { driverId: "d2", position: driverPos(2) });
    await flush();

    expect([...result.current.trips.values()].map((t) => [t.id, t.state])).toEqual([
      ["t1", "DriverAssigned"],
      ["t2", "Requested"],
    ]);
    expect([...result.current.drivers].map(([id, d]) => [id, d.lat])).toEqual([
      ["d1", 1.5],
      ["d2", 2],
    ]);
    unmount();
  });

  it("removes a trip once it reaches a terminal state", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFleet());
    await flush();

    s.send("snapshot", { trips: [trip("t1", "InProgress")], drivers: {} });
    await flush();
    expect(result.current.trips.has("t1")).toBe(true);

    s.send("trip", trip("t1", "Completed"));
    await flush();
    expect(result.current.trips.has("t1")).toBe(false);
    expect(result.current.snapshots).toBe(1);
    unmount();
  });

  it("deletes a car once its position event is removed", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFleet());
    await flush();

    s.send("snapshot", { trips: [], drivers: { d1: driverPos(1) } });
    await flush();
    expect(result.current.drivers.has("d1")).toBe(true);

    s.send("position", { driverId: "d1", removed: true });
    await flush();
    expect(result.current.drivers.has("d1")).toBe(false);
    unmount();
  });
});
