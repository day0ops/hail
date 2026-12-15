import { skipToken, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import type { LngLat } from "../map/interpolate";
import { useApi } from "../api/ApiScope";
import type { ApiFetch } from "../api/client";
import { fetchRoute, NoRouteError, type Route } from "../map/route";
import { haversineMeters } from "./countdown";

/** Below this, pickup and drop-off count as the same place. */
const SAME_PLACE_M = 40;

/** Driving route lookup state for a pickup and drop-off pair. */
export type RouteState =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; route: Route }
  | { status: "error"; message: string };

const IDLE: RouteState = { status: "idle" };
const LOADING: RouteState = { status: "loading" };
const SAME_PLACE: RouteState = { status: "error", message: "Pickup and drop-off are the same place." };

async function loadRoute(api: ApiFetch, from: LngLat, to: LngLat, signal: AbortSignal): Promise<Route> {
  try {
    return await fetchRoute(api, from, to, signal);
  } catch (err) {
    if (!signal.aborted) console.warn("route:", err);
    throw err;
  }
}

/** Road route between two points via OSRM, refetched only when either point moves. */
export function useRoute(from: LngLat | null | undefined, to: LngLat | null | undefined): RouteState {
  const tooClose = !!from && !!to && haversineMeters(from, to) < SAME_PLACE_M;
  const pair = from && to && !tooClose ? { from, to } : null;
  const api = useApi();
  const query = useQuery({
    queryKey: ["route", from?.lng, from?.lat, to?.lng, to?.lat],
    queryFn: pair ? ({ signal }) => loadRoute(api, pair.from, pair.to, signal) : skipToken,
  });

  const { data, error } = query;
  return useMemo((): RouteState => {
    if (!from || !to) return IDLE;
    if (tooClose) return SAME_PLACE;
    if (data) return { status: "ready", route: data };
    if (error) {
      const message =
        error instanceof NoRouteError
          ? "There's no driving route between these places."
          : "We couldn't load the route. Try again in a moment.";
      return { status: "error", message };
    }
    return LOADING;
  }, [from, to, tooClose, data, error]);
}

/** The route's points to frame, or the given places until the route is ready. */
export function routePoints(route: RouteState, fallback: (LngLat | null | undefined)[]): LngLat[] {
  if (route.status === "ready") return route.route.geometry.coordinates.map(([lng, lat]) => ({ lng: lng!, lat: lat! }));
  return fallback.filter((p): p is LngLat => !!p);
}

/** The route's snapped endpoint for a place, or the place itself until the route is ready. */
export function snapped(place: LngLat | null, route: RouteState, end: "start" | "end"): LngLat | null {
  if (!place) return null;
  const coords = route.status === "ready" ? route.route.geometry.coordinates : [];
  const c = end === "start" ? coords[0] : coords[coords.length - 1];
  return c ? { lng: c[0]!, lat: c[1]! } : place;
}
