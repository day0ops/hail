import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTokenProvider } from "../api/client";
import { queryWrapper } from "../test/query";
import { useRoute } from "./useRoute";

const fetchMock = vi.fn<typeof fetch>();

const a = { lng: -122.4194, lat: 37.7749 };
const b = { lng: -122.4083, lat: 37.7837 };
const c = { lng: -122.3934, lat: 37.7955 };

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

const osrm = (distance: number) => ({
  code: "Ok",
  routes: [{ geometry: { type: "LineString", coordinates: [[a.lng, a.lat], [b.lng, b.lat]] }, distance, duration: 60 }],
});

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  vi.spyOn(console, "warn").mockImplementation(() => {});
  setTokenProvider(() => Promise.resolve("tok"));
});

afterEach(() => {
  fetchMock.mockReset();
  setTokenProvider(undefined);
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useRoute", () => {
  it("is idle without both points and flags the same place without fetching", () => {
    const wrapper = queryWrapper();
    expect(renderHook(() => useRoute(a, null), { wrapper }).result.current).toEqual({ status: "idle" });
    expect(renderHook(() => useRoute(a, { lng: a.lng, lat: a.lat + 0.0001 }), { wrapper }).result.current).toEqual({
      status: "error",
      message: "Pickup and drop-off are the same place.",
    });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("loads the route, then aborts it when a point moves", async () => {
    let first: AbortSignal | undefined;
    fetchMock
      .mockImplementationOnce((_, init) => {
        first = init?.signal ?? undefined;
        return new Promise(() => {});
      })
      .mockResolvedValueOnce(json(osrm(1500)));
    const { result, rerender } = renderHook(({ to }) => useRoute(a, to), { wrapper: queryWrapper(), initialProps: { to: b } });
    expect(result.current).toEqual({ status: "loading" });
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(1));

    rerender({ to: c });
    await waitFor(() => expect(result.current.status).toBe("ready"));
    expect(first?.aborted).toBe(true);
    expect(result.current).toMatchObject({ route: { distanceMeters: 1500 } });
  });

  it("explains a NoRoute answer", async () => {
    fetchMock.mockResolvedValue(json({ code: "NoRoute", message: "Impossible route" }, 400));
    const { result } = renderHook(() => useRoute(a, b), { wrapper: queryWrapper() });
    await waitFor(() =>
      expect(result.current).toEqual({ status: "error", message: "There's no driving route between these places." }),
    );
  });

  it("falls back to a generic message for other failures", async () => {
    fetchMock.mockResolvedValue(json({ error: { code: "internal", message: "x" } }, 502));
    const { result } = renderHook(() => useRoute(a, b), { wrapper: queryWrapper() });
    await waitFor(() =>
      expect(result.current).toEqual({ status: "error", message: "We couldn't load the route. Try again in a moment." }),
    );
  });
});
