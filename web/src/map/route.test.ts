import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTokenProvider } from "../api/client";
import { fetchRoute, NoRouteError, parseRoute } from "./route";

const ok = {
  code: "Ok",
  routes: [
    {
      geometry: {
        type: "LineString",
        coordinates: [
          [-122.4194, 37.7749],
          [-122.4083, 37.7837],
        ],
      },
      distance: 1523.4,
      duration: 301.2,
    },
  ],
  waypoints: [],
};

describe("parseRoute", () => {
  it("parses an OSRM fixture", () => {
    expect(parseRoute(ok as never)).toEqual({
      geometry: ok.routes[0]!.geometry,
      distanceMeters: 1523.4,
      durationSeconds: 301.2,
    });
  });

  it("maps NoRoute to a typed error", () => {
    expect(() => parseRoute({ code: "NoRoute", message: "Impossible route" })).toThrow(NoRouteError);
  });

  it("rejects other OSRM codes as plain errors", () => {
    expect(() => parseRoute({ code: "InvalidQuery" })).toThrow(/InvalidQuery/);
  });
});

describe("fetchRoute", () => {
  const fetchMock = vi.fn<typeof fetch>();
  beforeEach(() => {
    vi.stubGlobal("fetch", fetchMock);
    setTokenProvider(() => Promise.resolve("tok"));
  });
  afterEach(() => {
    fetchMock.mockReset();
    vi.unstubAllGlobals();
    setTokenProvider(undefined);
  });

  it("requests lng,lat pairs with full geojson geometry", async () => {
    fetchMock.mockResolvedValue(new Response(JSON.stringify(ok)));
    await fetchRoute({ lng: -122.4194, lat: 37.7749 }, { lng: -122.4083, lat: 37.7837 });
    expect(fetchMock.mock.calls[0]![0]).toBe(
      "/api/route/route/v1/driving/-122.4194,37.7749;-122.4083,37.7837?overview=full&geometries=geojson",
    );
  });

  it("maps an HTTP 400 NoRoute body to NoRouteError", async () => {
    fetchMock.mockResolvedValue(new Response(JSON.stringify({ code: "NoRoute", message: "x" }), { status: 400 }));
    await expect(fetchRoute({ lng: 0, lat: 0 }, { lng: 1, lat: 1 })).rejects.toBeInstanceOf(NoRouteError);
  });
});
