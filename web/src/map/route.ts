import type { LineString } from "geojson";
import { ApiError, type ApiFetch } from "../api/client";
import type { LngLat } from "./interpolate";

export interface Route {
  geometry: LineString;
  distanceMeters: number;
  durationSeconds: number;
}

/** Thrown when OSRM finds no drivable route between the two points. */
export class NoRouteError extends Error {
  constructor(message = "No route between the given points") {
    super(message);
    this.name = "NoRouteError";
  }
}

interface OSRMResponse {
  code: string;
  message?: string;
  routes?: { geometry: LineString; distance: number; duration: number }[];
}

/** Parses an OSRM route response, mapping NoRoute to NoRouteError. */
export function parseRoute(body: OSRMResponse): Route {
  if (body.code === "NoRoute") throw new NoRouteError(body.message);
  const best = body.code === "Ok" ? body.routes?.[0] : undefined;
  if (!best) throw new Error(`route: OSRM ${body.code}${body.message ? `: ${body.message}` : ""}`);
  return { geometry: best.geometry, distanceMeters: best.distance, durationSeconds: best.duration };
}

/** Fetches the driving route between two points through the authenticated /api/route proxy; signal cancels it. */
export async function fetchRoute(api: ApiFetch, from: LngLat, to: LngLat, signal?: AbortSignal): Promise<Route> {
  const coords = `${from.lng},${from.lat};${to.lng},${to.lat}`;
  try {
    const body = await api<OSRMResponse>(
      `/api/route/route/v1/driving/${coords}?overview=full&geometries=geojson`,
      { signal },
    );
    return parseRoute(body);
  } catch (err) {
    if (err instanceof ApiError && err.code === "NoRoute") throw new NoRouteError(err.message);
    throw err;
  }
}
