import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DriverPosition, TripView } from "../../ride/types";
import { queryWrapper } from "../../test/query";
import { json } from "../../trips/fixtures";
import { driver, trip } from "./fixtures";
import { useTripLegs } from "./useTripLegs";

const fetchMock = vi.fn<typeof fetch>();

const line = { type: "LineString", coordinates: [[-122.42, 37.78], [-122.41, 37.78]] };
const ok = () => json({ code: "Ok", routes: [{ geometry: line, distance: 900, duration: 60 }] });

const enroute = (over: Partial<TripView> = {}) => trip("t1", { state: "DriverAssigned", driverId: "d1", ...over });
const car = (over: Partial<DriverPosition> = {}) => driver({ status: "enroute", tripId: "t1", speed: 10, ...over });

function render(t: TripView, d?: DriverPosition) {
  const props = (tv: TripView | null, dp?: DriverPosition) => ({
    trips: new Map(tv ? [[tv.id, tv]] : []),
    drivers: new Map(dp ? [["d1", dp]] : []),
  });
  const hook = renderHook(({ trips, drivers }) => useTripLegs(trips, drivers), { wrapper: queryWrapper(), initialProps: props(t, d) });
  return { ...hook, show: (tv: TripView | null, dp?: DriverPosition) => hook.rerender(props(tv, dp)) };
}

const paths = () => fetchMock.mock.calls.map(([url]) => String(url).replace(/^.*driving\/|\?.*$/g, ""));
const APPROACH = "-122.42,37.78;-122.41,37.78";
const RIDE = "-122.41,37.78;-122.4,37.78";

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  vi.spyOn(console, "warn").mockImplementation(() => {});
});

afterEach(() => {
  fetchMock.mockReset();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useTripLegs", () => {
  it("requests nothing while searching, or before the car's position belongs to the trip", async () => {
    const { show } = render(trip("t1"));
    show(enroute(), driver());
    await act(async () => {});
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("requests each leg once, however often the car moves", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(ok()));
    const { result, show } = render(enroute(), car());
    await waitFor(() => expect(result.current.get("t1")?.approach).toEqual(line));
    show(enroute(), car({ lng: -122.415 }));
    show(enroute({ state: "DriverArrived" }), car({ lng: -122.41 }));
    await act(async () => {});
    expect(paths()).toEqual([APPROACH]);

    show(enroute({ state: "InProgress" }), car({ status: "ontrip" }));
    await waitFor(() => expect(result.current.get("t1")).toEqual({ onTrip: line }));
    expect(paths()).toEqual([APPROACH, RIDE]);
  });

  it("previews a guest's ride, and reuses that request once the guest is on the trip", async () => {
    fetchMock.mockImplementation(() => Promise.resolve(ok()));
    const { result, show } = render(enroute({ guest: true }), car());
    await waitFor(() => expect(result.current.get("t1")).toEqual({ approach: line, preview: line }));
    show(enroute({ guest: true, state: "InProgress" }), car({ status: "ontrip" }));
    expect(result.current.get("t1")).toEqual({ onTrip: line });
    expect(paths().sort()).toEqual([RIDE, APPROACH].sort());
  });

  it("aborts a leg when the phase changes, and every leg when the trip ends", async () => {
    const signals: AbortSignal[] = [];
    fetchMock.mockImplementation((_, init) => {
      signals.push(init!.signal!);
      return new Promise(() => {});
    });
    const { show } = render(enroute(), car());
    await waitFor(() => expect(signals).toHaveLength(1));
    show(enroute({ state: "InProgress" }), car({ status: "ontrip" }));
    await waitFor(() => expect(signals).toHaveLength(2));
    expect(signals[0]!.aborted).toBe(true);
    expect(signals[1]!.aborted).toBe(false);
    show(null);
    expect(signals[1]!.aborted).toBe(true);
  });

  it("draws no leg after a NoRoute answer, and does not ask again", async () => {
    vi.useFakeTimers();
    fetchMock.mockImplementation(() => Promise.resolve(json({ code: "NoRoute", message: "Impossible route" }, 400)));
    const { result, show } = render(enroute(), car());
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    show(enroute(), car({ lng: -122.415 }));
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(result.current.get("t1")?.approach).toBeUndefined();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("retries once after a network error, then gives up", async () => {
    vi.useFakeTimers();
    fetchMock.mockRejectedValueOnce(new TypeError("network")).mockImplementationOnce(() => Promise.resolve(ok()));
    const first = render(enroute(), car());
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    expect(first.result.current.get("t1")?.approach).toEqual(line);
    expect(fetchMock).toHaveBeenCalledTimes(2);
    first.unmount();

    fetchMock.mockReset();
    fetchMock.mockRejectedValue(new TypeError("network"));
    const second = render(enroute(), car());
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(second.result.current.get("t1")?.approach).toBeUndefined();
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });
});
