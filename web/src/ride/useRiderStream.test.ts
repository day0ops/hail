import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { applyEvent, backoffMs, mergeTrip, useRiderStream } from "./useRiderStream";
import type { TripView } from "./types";

const accessToken = vi.fn<(opts?: { refresh?: boolean }) => Promise<string>>();
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ accessToken }) }));

const fetchMock = vi.fn<typeof fetch>();

function trip(state: TripView["state"], version: number, id = "t1"): TripView {
  return {
    id,
    riderId: "r1",
    riderTier: "beta",
    guest: false,
    pickup: { lat: 1, lng: 2, label: "A" },
    dropoff: { lat: 3, lng: 4, label: "B" },
    fareCents: 1200,
    currency: "USD",
    pricingVersion: "v1",
    driverId: "drv-001",
    state,
    version,
  };
}

/** A 200 SSE response whose body the test writes to. */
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

const authHeader = (call: number) => new Headers(fetchMock.mock.calls[call]![1]?.headers).get("Authorization");

describe("useRiderStream", () => {
  it("replaces the state with each connection's snapshot and keeps the last state while reconnecting", async () => {
    const first = sseResponse();
    const second = sseResponse();
    fetchMock.mockResolvedValueOnce(first.res).mockResolvedValueOnce(second.res);
    const { result, unmount } = renderHook(() => useRiderStream());
    await flush();

    first.send("snapshot", { trip: trip("Requested", 1) });
    first.send("trip", trip("DriverAssigned", 2));
    await flush();
    expect(result.current.status).toBe("live");
    expect(result.current.view?.trip?.state).toBe("DriverAssigned");

    first.close();
    await flush();
    expect(result.current.status).toBe("reconnecting");
    expect(result.current.view?.trip?.state).toBe("DriverAssigned");

    await act(() => vi.advanceTimersByTimeAsync(1000));
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(authHeader(1)).toBe("Bearer tok-2");

    second.send("snapshot", { trip: null });
    await flush();
    expect(result.current.status).toBe("live");
    expect(result.current.view).toEqual({ trip: null, driver: undefined });
    unmount();
  });

  it("forces a token refresh after a 401 and reconnects at once", async () => {
    const ok = sseResponse();
    fetchMock.mockResolvedValueOnce(new Response("", { status: 401 })).mockResolvedValueOnce(ok.res);
    const { result, unmount } = renderHook(() => useRiderStream());
    await flush();

    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(accessToken).toHaveBeenNthCalledWith(1, undefined);
    expect(accessToken).toHaveBeenNthCalledWith(2, { refresh: true });
    expect(authHeader(1)).toBe("Bearer tok-2");

    ok.send("snapshot", { trip: null });
    await flush();
    expect(result.current.status).toBe("live");
    unmount();
  });

  it("backs off 1, 2, 4, then 8 s between failed connects", async () => {
    fetchMock.mockRejectedValue(new TypeError("network down"));
    const { result, unmount } = renderHook(() => useRiderStream());
    await flush();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(result.current.status).toBe("reconnecting");

    const waits = [1000, 2000, 4000, 8000, 8000, 8000];
    for (const [i, ms] of waits.entries()) {
      await act(() => vi.advanceTimersByTimeAsync(ms - 1));
      expect(fetchMock).toHaveBeenCalledTimes(i + 1);
      await act(() => vi.advanceTimersByTimeAsync(1));
      expect(fetchMock).toHaveBeenCalledTimes(i + 2);
    }
    unmount();
  });

  it("aborts the connection on unmount", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { unmount } = renderHook(() => useRiderStream());
    await flush();
    const signal = fetchMock.mock.calls[0]![1]?.signal;
    unmount();
    expect(signal?.aborted).toBe(true);
  });
});

describe("useRiderStream lifecycle", () => {
  it("never fetches when unmounted while the token is pending", async () => {
    let release!: (t: string) => void;
    accessToken.mockImplementationOnce(() => new Promise((r) => (release = r)));
    const { unmount } = renderHook(() => useRiderStream());
    await flush();
    unmount();
    release("tok-late");
    await flush();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("reports unavailable after repeated failed first connects, and keeps retrying", async () => {
    const s = sseResponse();
    fetchMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useRiderStream());
    await flush();
    expect(result.current.status).toBe("reconnecting");

    await act(() => vi.advanceTimersByTimeAsync(backoffMs(0)));
    expect(result.current.status).toBe("reconnecting");
    await act(() => vi.advanceTimersByTimeAsync(backoffMs(1)));
    expect(result.current.status).toBe("unavailable");

    await act(() => vi.advanceTimersByTimeAsync(backoffMs(2)));
    expect(fetchMock).toHaveBeenCalledTimes(4);
    s.send("snapshot", { trip: null });
    await flush();
    expect(result.current.status).toBe("live");
    unmount();
  });

  it("ignores trip and position events that arrive before the snapshot", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useRiderStream());
    await flush();

    s.send("trip", trip("DriverAssigned", 2));
    s.send("position", { driverId: "drv-001", position: { lat: 5, lng: 6, heading: 0, speed: 10 } });
    await flush();
    expect(result.current.view).toBeNull();
    expect(result.current.status).toBe("connecting");

    s.send("snapshot", { trip: trip("Requested", 1) });
    s.send("trip", trip("DriverAssigned", 2));
    await flush();
    expect(result.current.view?.trip?.state).toBe("DriverAssigned");
    unmount();
  });

  it("aborts a 401 response before retrying", async () => {
    fetchMock.mockResolvedValueOnce(new Response("", { status: 401 })).mockResolvedValueOnce(sseResponse().res);
    const { unmount } = renderHook(() => useRiderStream());
    await flush();
    expect(fetchMock.mock.calls[0]![1]?.signal?.aborted).toBe(true);
    unmount();
  });
});

describe("backoffMs", () => {
  it("caps at 8 s", () => {
    expect([0, 1, 2, 3, 4, 10].map(backoffMs)).toEqual([1000, 2000, 4000, 8000, 8000, 8000]);
  });
});

describe("mergeTrip and applyEvent", () => {
  it("ignores an older version of the same trip", () => {
    const view = { trip: trip("DriverAssigned", 2) };
    expect(mergeTrip(view, trip("Requested", 1))).toBe(view);
  });

  it("starts fresh for a different trip and drops the driver once terminal", () => {
    const driver = { lat: 0, lng: 0 } as never;
    expect(mergeTrip({ trip: trip("Completed", 5), driver }, trip("Requested", 1, "t2"))).toEqual({
      trip: trip("Requested", 1, "t2"),
    });
    expect(mergeTrip({ trip: trip("InProgress", 4), driver }, trip("Completed", 5)).driver).toBeUndefined();
  });

  it("keeps a payment status the command response does not carry", () => {
    const view = { trip: { ...trip("Completed", 5), paymentStatus: "captured" as const } };
    expect(mergeTrip(view, trip("Completed", 5)).trip?.paymentStatus).toBe("captured");
  });

  it("applies only the current trip's driver positions", () => {
    const view = { trip: trip("DriverAssigned", 2) };
    const pos = { lat: 5, lng: 6, heading: 0, speed: 10 };
    expect(applyEvent(view, { event: "position", data: JSON.stringify({ driverId: "drv-001", position: pos }) })?.driver).toEqual(pos);
    expect(applyEvent(view, { event: "position", data: JSON.stringify({ driverId: "drv-009", position: pos }) })).toBe(view);
    expect(
      applyEvent({ ...view, driver: pos as never }, { event: "position", data: JSON.stringify({ driverId: "drv-001", removed: true }) })
        ?.driver,
    ).toBeUndefined();
  });
});
