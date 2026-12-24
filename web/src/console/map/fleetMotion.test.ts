import type { LineString } from "geojson";
import { describe, expect, it } from "vitest";
import type { DriverPosition, TripState } from "../../ride/types";
import { driver, trip } from "./fixtures";
import { FADE_MS, FleetMotion, GLIDE_MS, type FleetFrame, type FleetView } from "./fleetMotion";

const view = (over: Partial<FleetView> = {}): FleetView => ({ trips: new Map(), drivers: new Map(), legs: new Map(), snapshots: 1, ...over });
const line = (...coordinates: number[][]): LineString => ({ type: "LineString", coordinates });
const ride = line([-122.41, 37.78], [-122.405, 37.78], [-122.4, 37.78]);

const carAt = (f: FleetFrame, i = 0) => (f.cars.features[i]!.geometry as { coordinates: number[] }).coordinates;
const kinds = (f: FleetFrame) => [...f.legs.features, ...f.points.features].map((x) => x.properties.kind);
const opacities = (f: FleetFrame) => [...f.legs.features, ...f.points.features].map((x) => x.properties.opacity);

const onTrip = (guest = false) =>
  view({
    trips: new Map([["t1", trip("t1", { state: "InProgress", driverId: "d1", guest })]]),
    drivers: new Map([["d1", driver({ status: "ontrip", tripId: "t1", lng: -122.408 })]]),
    legs: new Map([["t1", { onTrip: ride }]]),
  });

describe("FleetMotion cars", () => {
  it("glides a car updated every second to its new position over a second and turns it the short way", () => {
    const m = new FleetMotion();
    m.update(view({ drivers: new Map([["d1", driver({ lng: -122.42, heading: 350 })]]) }), 0);
    m.update(view({ drivers: new Map([["d1", driver({ lng: -122.4198, heading: 10 })]]) }), 1000);
    expect(carAt(m.frame(1000))[0]).toBeCloseTo(-122.42, 6);
    const half = m.frame(1000 + GLIDE_MS / 2);
    expect(carAt(half)[0]).toBeCloseTo(-122.4199, 6);
    expect(half.cars.features[0]!.properties.heading).toBeCloseTo(0, 6);
    expect(carAt(m.frame(1000 + GLIDE_MS))[0]).toBeCloseTo(-122.4198, 6);
  });

  it("puts a car that moved while no frame was drawn where it is now, not where it was last drawn", () => {
    const m = new FleetMotion();
    for (let s = 0; s <= 60; s++) {
      m.update(view({ drivers: new Map([["d1", driver({ lng: -122.42 + s * 0.0002 })]]) }), s * 1000);
    }
    expect(carAt(m.frame(61_000))[0]).toBeCloseTo(-122.408, 6);
  });

  it("keeps an idle car moving until its next update, 3 s later", () => {
    const m = new FleetMotion();
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.78 })]]) }), 0);
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.7806 })]]) }), 3000);
    expect(carAt(m.frame(5000))[1]).toBeCloseTo(37.7804, 6);
    expect(carAt(m.frame(5500))[1]).toBeCloseTo(37.7805, 6);
    expect(m.settledAt).toBe(6000);
  });

  it("glides through an idle car's longest ordinary step, 4 s at 25 m/s", () => {
    const m = new FleetMotion();
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.78 })]]) }), 0);
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.7809 })]]) }), 4000);
    expect(carAt(m.frame(6000))[1]).toBeCloseTo(37.78045, 6);
  });

  it("never glides for longer than 4 s or shorter than 1 s, however far apart the updates", () => {
    const m = new FleetMotion();
    const at = (lat: number) => view({ drivers: new Map([["d1", driver({ lat })]]) });
    m.update(at(37.78), 0);
    m.update(at(37.7804), 20_000);
    expect(m.settledAt).toBe(24_000);
    m.update(at(37.7808), 30_000);
    m.update(at(37.7809), 30_100);
    expect(carAt(m.frame(31_100))[1]).toBeCloseTo(37.7809, 6);
    expect(carAt(m.frame(31_000))[1]).toBeLessThan(37.7809);
  });

  it("catches up within a second when an idle car is dispatched", () => {
    const m = new FleetMotion();
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.78 })]]) }), 0);
    m.update(view({ drivers: new Map([["d1", driver({ lat: 37.7806, status: "enroute", tripId: "t1" })]]) }), 3000);
    expect(carAt(m.frame(3000 + GLIDE_MS))[1]).toBeCloseTo(37.7806, 6);
  });

  it("does not glide a car across the city after a gap in its positions", () => {
    const m = new FleetMotion();
    m.update(view({ drivers: new Map([["d1", driver({ lng: -122.42 })]]) }), 0);
    m.update(view({ drivers: new Map([["d1", driver({ lng: -122.4 })]]) }), 1000);
    expect(carAt(m.frame(1000))[0]).toBe(-122.4);
  });

  it("marks cars idle, simulator or guest, and idle again as soon as their trip is over", () => {
    const m = new FleetMotion();
    const guest = onTrip(true);
    m.update(guest, 0);
    expect(m.frame(0).cars.features[0]!.properties.kind).toBe("guest");
    m.update(onTrip(false), 0);
    expect(m.frame(0).cars.features[0]!.properties.kind).toBe("sim");
    // The car reports ontrip for up to a second after the trip completes.
    m.update({ ...guest, trips: new Map() }, 0);
    expect(m.frame(0).cars.features[0]!.properties.kind).toBe("idle");
  });

  it("names the guest on their car from the assignment to the drop-off, and nobody on any other", () => {
    const m = new FleetMotion();
    const code = (status: DriverPosition["status"], state: TripState, guest = true) => {
      const t = trip("t1", { state, driverId: "d1", guest });
      m.update(view({ trips: new Map([["t1", t]]), drivers: new Map([["d1", driver({ status, tripId: "t1" })]]) }), 0);
      return m.frame(0).cars.features[0]!.properties.code;
    };
    expect(code("enroute", "DriverAssigned")).toBe("4F2A");
    expect(code("enroute", "DriverArrived")).toBe("4F2A");
    expect(code("ontrip", "InProgress")).toBe("4F2A");
    expect(code("ontrip", "InProgress", false)).toBe("");
    m.update(view({ drivers: new Map([["d1", driver({ status: "ontrip", tripId: "t1" })]]) }), 0);
    expect(m.frame(0).cars.features[0]!.properties.code).toBe("");
  });
});

describe("FleetMotion trips", () => {
  it("draws the pin with a halo while searching, and only the pin once a driver is assigned", () => {
    const m = new FleetMotion();
    m.update(view({ trips: new Map([["t1", trip("t1")]]) }), 0);
    expect(kinds(m.frame(0))).toEqual(["halo", "rider"]);
    m.update(view({ trips: new Map([["t1", trip("t1", { state: "DriverAssigned" })]]) }), 0);
    expect(kinds(m.frame(0))).toEqual(["rider"]);
  });

  it("starts the approach at the pickup, so its dots hold still while the car end shortens", () => {
    const approach = line([-122.42, 37.78], [-122.415, 37.78], [-122.41, 37.78]);
    const m = new FleetMotion();
    m.update(
      view({
        trips: new Map([["t1", trip("t1", { state: "DriverAssigned", driverId: "d1" })]]),
        drivers: new Map([["d1", driver({ status: "enroute", tripId: "t1", lng: -122.417 })]]),
        legs: new Map([["t1", { approach }]]),
      }),
      0,
    );
    const { coordinates } = m.frame(0).legs.features[0]!.geometry as LineString;
    expect(coordinates[0]).toEqual([-122.41, 37.78]);
    expect(coordinates.at(-1)![0]).toBeCloseTo(-122.417, 6);
    expect(approach.coordinates[0]).toEqual([-122.42, 37.78]);
  });

  it("trims the ride to where the car is drawn, not to its latest position", () => {
    const m = new FleetMotion();
    const start = onTrip();
    m.update(start, 0);
    m.update({ ...start, drivers: new Map([["d1", driver({ status: "ontrip", tripId: "t1", lng: -122.4078 })]]) }, 1000);
    const frame = m.frame(1500);
    const { coordinates } = frame.legs.features[0]!.geometry as LineString;
    expect(coordinates[0]![0]).toBeCloseTo(-122.4079, 6);
    expect(coordinates[0]![0]).toBeCloseTo(carAt(frame)[0]!, 6);
    expect(kinds(frame)).toEqual(["ontrip", "dropoff"]);
  });

  it("puts pin and ring on the road ends of their legs", () => {
    const m = new FleetMotion();
    m.update({ ...onTrip(), legs: new Map([["t1", { onTrip: line([-122.41, 37.7801], [-122.4, 37.7802]) }]]) }, 0);
    expect(m.frame(0).points.features[0]!.geometry.coordinates).toEqual([-122.4, 37.7802]);
  });

  it("fades out a trip that ended", () => {
    const m = new FleetMotion();
    m.update(onTrip(), 0);
    m.update({ ...onTrip(), trips: new Map(), legs: new Map() }, 1000);
    expect(opacities(m.frame(1000))).toEqual([1, 1]);
    expect(opacities(m.frame(1000 + FADE_MS / 2))).toEqual([0.5, 0.5]);
    expect(m.frame(1000 + FADE_MS).legs.features).toEqual([]);
    expect(m.frame(1000 + FADE_MS).points.features).toEqual([]);
  });

  it("drops trips missing from a new snapshot, and any fade in progress, at once", () => {
    const m = new FleetMotion();
    m.update({ ...onTrip(), trips: new Map([...onTrip().trips, ["t2", trip("t2")]]) }, 0);
    m.update(onTrip(), 100);
    expect(m.frame(100).points.features.length).toBeGreaterThan(1);
    m.update(view({ snapshots: 2 }), 200);
    expect(m.frame(200).legs.features).toEqual([]);
    expect(m.frame(200).points.features).toEqual([]);
  });

  it("is settled once every glide and fade has finished", () => {
    const m = new FleetMotion();
    m.update(onTrip(), 0);
    expect(m.settledAt).toBe(GLIDE_MS);
  });
});
