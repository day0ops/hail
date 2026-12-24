import type { Feature, FeatureCollection, LineString, Point } from "geojson";
import { interpolate, type LngLat, type Pose } from "../../map/interpolate";
import { haversineMeters, remainingLine } from "../../ride/countdown";
import type { DriverPosition, TripView } from "../../ride/types";
import { tripDriver, tripPhase } from "./tripPhase";
import type { TripLegs } from "./useTripLegs";

/**
 * The shortest glide to a new position, and the one for a car's first update
 * or a change of status. Otherwise a glide lasts as long as the gap since the
 * car's previous update: 1 s on a trip, 3 s idle.
 */
export const GLIDE_MS = 1000;

const MAX_GLIDE_MS = 4000;

/** How long an ended trip's pin and leg take to disappear. */
export const FADE_MS = 600;

// The simulator's idle cars report every 3 s at up to 25 m/s, and a late tick makes it 4 s, so 100 m
// is an ordinary step. Twice that is a gap in the stream or a reset, and gliding there would cross whole blocks.
const MAX_GLIDE_M = 200;

/** Everything the map animates between updates. */
export interface FleetView {
  trips: ReadonlyMap<string, TripView>;
  drivers: ReadonlyMap<string, DriverPosition>;
  legs: ReadonlyMap<string, TripLegs>;
  /** useOpsFleet's snapshot count. */
  snapshots: number;
}

/** Whose car it is, which decides its colour. */
export type CarKind = "idle" | "sim" | "guest";

/** Properties of a leg or pin, matched by the layers in fleetLayers.ts. */
export interface TripProps {
  kind: "approach" | "preview" | "ontrip" | "dropoff" | "halo" | "rider";
  guest: boolean;
  opacity: number;
}

export interface CarProps {
  kind: CarKind;
  /** The guest's code, or empty for a car without a guest. */
  code: string;
  heading: number;
}

/** One drawable moment of the fleet, one collection per map source. */
export interface FleetFrame {
  cars: FeatureCollection<Point, CarProps>;
  legs: FeatureCollection<LineString, TripProps>;
  points: FeatureCollection<Point, TripProps>;
}

interface Glide {
  from: Pose;
  to: Pose;
  start: number;
  duration: number;
}

interface TripDrawing {
  legs: Feature<LineString, TripProps>[];
  points: Feature<Point, TripProps>[];
}

const point = <P>(at: readonly number[], properties: P): Feature<Point, P> => ({
  type: "Feature",
  geometry: { type: "Point", coordinates: [...at] },
  properties,
});

const collection = <G extends Point | LineString, P>(features: Feature<G, P>[]): FeatureCollection<G, P> => ({
  type: "FeatureCollection",
  features,
});

/** Where to draw the rider: the road end of the car's approach, or the place itself until that loads. */
export function pickupPoint(trip: TripView, legs: TripLegs | undefined): readonly number[] {
  return legs?.approach?.coordinates.at(-1) ?? [trip.pickup.lng, trip.pickup.lat];
}

/** The four characters that tell a guest from the others, as in "Guest 1B57". */
export function guestCode(trip: TripView): string {
  return trip.riderId.slice(0, 4).toUpperCase();
}

function carProps(driver: DriverPosition, trips: ReadonlyMap<string, TripView>): Pick<CarProps, "kind" | "code"> {
  // A car reports ontrip for up to a second after its trip completes, so the trip has to be live too.
  const trip = driver.status === "idle" ? undefined : trips.get(driver.tripId);
  if (!trip) return { kind: "idle", code: "" };
  return trip.guest ? { kind: "guest", code: guestCode(trip) } : { kind: "sim", code: "" };
}

function drawTrip(trip: TripView, driver: DriverPosition | undefined, legs: TripLegs | undefined, car: LngLat | undefined): TripDrawing {
  const props = (kind: TripProps["kind"]): TripProps => ({ kind, guest: trip.guest, opacity: 1 });
  const line = (kind: TripProps["kind"], coordinates: number[][]): Feature<LineString, TripProps> => ({
    type: "Feature",
    geometry: { type: "LineString", coordinates },
    properties: props(kind),
  });
  const ahead = ({ coordinates }: LineString) => (car ? remainingLine(coordinates, car) : coordinates);

  switch (tripPhase(trip, driver)) {
    case "searching": {
      const at = pickupPoint(trip, legs);
      return { legs: [], points: [point(at, props("halo")), point(at, props("rider"))] };
    }
    case "enroute":
      return {
        legs: [
          ...(legs?.preview ? [line("preview", legs.preview.coordinates)] : []),
          // Dashes are laid out from a line's start; starting at the still end keeps the dots from crawling.
          ...(legs?.approach ? [line("approach", ahead(legs.approach).toReversed())] : []),
        ],
        points: [point(pickupPoint(trip, legs), props("rider"))],
      };
    case "ontrip": {
      const end = legs?.onTrip?.coordinates.at(-1) ?? [trip.dropoff.lng, trip.dropoff.lat];
      return { legs: legs?.onTrip ? [line("ontrip", ahead(legs.onTrip))] : [], points: [point(end, props("dropoff"))] };
    }
    case "done":
      return { legs: [], points: [] };
  }
}

function faded<G extends Point | LineString>(features: Feature<G, TripProps>[], opacity: number): Feature<G, TripProps>[] {
  return features.map((f) => ({ ...f, properties: { ...f.properties, opacity } }));
}

/**
 * The fleet between updates: cars glide to each new position, legs shorten
 * with the car as drawn, and ended trips fade out. Every pose comes from the
 * clock rather than from the last frame, so a tab that was hidden shows cars
 * where they are now.
 */
export class FleetMotion {
  /** When the last glide or fade finishes; nothing changes after it until the next update. */
  settledAt = 0;
  private view: FleetView = { trips: new Map(), drivers: new Map(), legs: new Map(), snapshots: 0 };
  private readonly glides = new Map<string, Glide>();
  private readonly fading = new Map<string, { drawing: TripDrawing; start: number }>();

  /** Takes a new fleet state at time now, in ms. */
  update(next: FleetView, now: number): void {
    const prev = this.view;
    if (next.snapshots !== prev.snapshots) {
      this.fading.clear();
    } else {
      for (const [id, trip] of prev.trips) {
        if (next.trips.has(id)) continue;
        this.fading.set(id, { drawing: this.draw(trip, now), start: now });
        this.settledAt = Math.max(this.settledAt, now + FADE_MS);
      }
    }

    for (const id of this.glides.keys()) if (!next.drivers.has(id)) this.glides.delete(id);
    for (const [id, driver] of next.drivers) {
      const before = prev.drivers.get(id);
      if (driver === before) continue;
      const to: Pose = { lng: driver.lng, lat: driver.lat, heading: driver.heading };
      const from = this.pose(id, now);
      const last = this.glides.get(id);
      // A dispatched car leaves its idle pace at once, or it would trail the leg it now drives.
      const duration =
        last && before?.status === driver.status ? Math.min(Math.max(now - last.start, GLIDE_MS), MAX_GLIDE_MS) : GLIDE_MS;
      this.glides.set(id, { from: from && haversineMeters(from, to) <= MAX_GLIDE_M ? from : to, to, start: now, duration });
      this.settledAt = Math.max(this.settledAt, now + duration);
    }
    this.view = next;
  }

  /** What to draw at time now, in ms. */
  frame(now: number): FleetFrame {
    const cars = [...this.view.drivers].map(([id, driver]) => {
      const { lng, lat, heading } = this.pose(id, now)!;
      return point([lng, lat], { ...carProps(driver, this.view.trips), heading });
    });
    const drawings = [...this.view.trips.values()].map((t) => this.draw(t, now));
    for (const [id, { drawing, start }] of this.fading) {
      const opacity = 1 - Math.max(0, now - start) / FADE_MS;
      if (opacity <= 0) this.fading.delete(id);
      else drawings.push({ legs: faded(drawing.legs, opacity), points: faded(drawing.points, opacity) });
    }
    return {
      cars: collection(cars),
      legs: collection(drawings.flatMap((d) => d.legs)),
      points: collection(drawings.flatMap((d) => d.points)),
    };
  }

  private pose(driverId: string, now: number): Pose | undefined {
    const glide = this.glides.get(driverId);
    return glide && interpolate(glide.from, glide.to, (now - glide.start) / glide.duration);
  }

  private draw(trip: TripView, now: number): TripDrawing {
    const driver = tripDriver(trip, this.view.drivers);
    const car = driver && this.pose(trip.driverId!, now);
    return drawTrip(trip, driver, this.view.legs.get(trip.id), car);
  }
}
