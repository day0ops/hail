import type { LngLat } from "../map/interpolate";
import type { DriverPosition } from "./types";

// Mirrors pkg/sim/pacing.go: legs are paced
// to a target duration and clamped to 4-25 m/s.
const MIN_SPEED = 4;
const MAX_SPEED = 25;
const PICKUP_TARGET_S = 20;
const TRIP_TARGET_S = 60;

/**
 * Seconds left on the simulated leg, paced by the car's live published
 * speed. Null when that speed is 0 or missing (dwelling, or just assigned
 * and not yet moving), since the real pace is unknown; callers show the
 * last value they had instead of guessing one.
 */
export function remainingSeconds(remainingMeters: number, speedMps: number): number | null {
  if (!Number.isFinite(speedMps) || speedMps <= 0) return null;
  return Math.ceil(Math.max(0, remainingMeters) / speedMps);
}

/** The speed in m/s the driver simulator paces a leg of this length at. */
export function legSpeed(distanceMeters: number, leg: "pickup" | "trip"): number {
  const target = leg === "pickup" ? PICKUP_TARGET_S : TRIP_TARGET_S;
  return Math.min(MAX_SPEED, Math.max(MIN_SPEED, distanceMeters / target));
}

/** Simulated duration of a leg of this length, as the driver simulator paces it. */
export function simulatedLegSeconds(distanceMeters: number, leg: "pickup" | "trip"): number {
  return Math.ceil(distanceMeters / legSpeed(distanceMeters, leg));
}

const EARTH_RADIUS_M = 6_371_008.8;
const RAD = Math.PI / 180;

/** Great-circle distance in metres. */
export function haversineMeters(a: LngLat, b: LngLat): number {
  const dLat = (b.lat - a.lat) * RAD;
  const dLng = (b.lng - a.lng) * RAD;
  const h = Math.sin(dLat / 2) ** 2 + Math.cos(a.lat * RAD) * Math.cos(b.lat * RAD) * Math.sin(dLng / 2) ** 2;
  return 2 * EARTH_RADIUS_M * Math.asin(Math.min(1, Math.sqrt(h)));
}

/** Total length of a [lng, lat] polyline in metres. */
export function lineMeters(coords: readonly number[][]): number {
  let total = 0;
  for (let i = 1; i < coords.length; i++) total += haversineMeters(toLngLat(coords[i - 1]!), toLngLat(coords[i]!));
  return total;
}

/** Nearest point on a [lng, lat] polyline to p, with the index of the vertex that ends its segment. */
function project(coords: readonly number[][], p: LngLat): { index: number; point: LngLat } {
  // Local equirectangular projection is accurate to well under a metre at city scale.
  const kx = Math.cos(p.lat * RAD);
  let best = Infinity;
  let bestIndex = 1;
  let bestT = 0;
  for (let i = 1; i < coords.length; i++) {
    const [ax, ay] = coords[i - 1]!;
    const [bx, by] = coords[i]!;
    const dx = (bx! - ax!) * kx;
    const dy = by! - ay!;
    const len2 = dx * dx + dy * dy;
    const t = len2 === 0 ? 0 : Math.min(1, Math.max(0, ((p.lng - ax!) * kx * dx + (p.lat - ay!) * dy) / len2));
    const ex = (ax! + (bx! - ax!) * t - p.lng) * kx;
    const ey = ay! + dy * t - p.lat;
    const d = ex * ex + ey * ey;
    if (d < best) {
      best = d;
      bestIndex = i;
      bestT = t;
    }
  }
  const a = toLngLat(coords[bestIndex - 1]!);
  const b = toLngLat(coords[bestIndex]!);
  return { index: bestIndex, point: { lng: a.lng + (b.lng - a.lng) * bestT, lat: a.lat + (b.lat - a.lat) * bestT } };
}

/**
 * Metres left along a [lng, lat] polyline after the point closest to p, so
 * a car slightly off the drawn line still counts down smoothly.
 */
export function remainingAlong(coords: readonly number[][], p: LngLat): number {
  if (coords.length < 2) return 0;
  const { index, point } = project(coords, p);
  return haversineMeters(point, toLngLat(coords[index]!)) + lineMeters(coords.slice(index));
}

/** The part of a [lng, lat] polyline still ahead of p, starting at p's nearest point on it. */
export function remainingLine(coords: readonly number[][], p: LngLat): number[][] {
  if (coords.length < 2) return [...coords];
  const { index, point } = project(coords, p);
  return [[point.lng, point.lat], ...coords.slice(index)];
}

function toLngLat(c: readonly number[]): LngLat {
  return { lng: c[0]!, lat: c[1]! };
}

/** Live countdown for the current leg, derived from simulated progress. */
export interface LegProgress {
  /** Seconds left, or undefined while the driver's position or pace is unknown. */
  seconds?: number;
  meters?: number;
  /** 0 to 1 along the leg. */
  fraction: number;
}

/**
 * Seconds, metres and fraction left on a leg, from the car's position along
 * the leg's route (or straight-line distance until the route loads). Seconds
 * are paced by the car's live published speed, so they go undefined whenever
 * that speed is 0 (dwelling, or just assigned and not yet moving) or the car
 * is not on this leg yet (its last cruising position can arrive after the
 * assignment, at a speed the leg won't have).
 */
export function legProgress(
  driver: DriverPosition | undefined,
  target: LngLat,
  route: readonly number[][] | null,
  leg: "pickup" | "trip",
): LegProgress {
  if (!driver) return { fraction: 0 };
  const onLeg = driver.status === (leg === "pickup" ? "enroute" : "ontrip");
  const secondsFor = (meters: number) => (onLeg ? (remainingSeconds(meters, driver.speed) ?? undefined) : undefined);
  if (!route || route.length < 2) {
    const meters = haversineMeters(driver, target);
    return { meters, seconds: secondsFor(meters), fraction: 0 };
  }
  const meters = remainingAlong(route, driver);
  const total = lineMeters(route);
  return { meters, seconds: secondsFor(meters), fraction: total > 0 ? 1 - meters / total : 1 };
}

/** "45 sec", "1 min", "12 min": the countdown copy for a number of seconds. */
export function formatCountdown(seconds: number): string {
  if (seconds < 60) return `${Math.max(0, Math.round(seconds))} sec`;
  return `${Math.round(seconds / 60)} min`;
}

const METERS_PER_MILE = 1609.344;
const FEET_PER_METER = 3.28084;

/** US display units for a metric distance: "350 ft" below 0.1 mi, then "0.7 mi", "12 mi". */
export function formatDistance(meters: number): string {
  const miles = Math.max(0, meters) / METERS_PER_MILE;
  if (miles < 0.1) return `${Math.round((miles * METERS_PER_MILE * FEET_PER_METER) / 50) * 50} ft`;
  return miles < 10 ? `${miles.toFixed(1)} mi` : `${Math.round(miles)} mi`;
}
