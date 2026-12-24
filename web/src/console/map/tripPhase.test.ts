import { describe, expect, it } from "vitest";
import type { DriverPosition, TripState } from "../../ride/types";
import { driver, trip } from "./fixtures";
import { tripDriver, tripPhase } from "./tripPhase";

describe("tripPhase", () => {
  const onLeg = (status: DriverPosition["status"], tripId = "t1") => driver({ status, tripId });
  it.each<[TripState, DriverPosition | undefined, string]>([
    ["Requested", undefined, "searching"],
    ["DriverAssigned", undefined, "enroute"],
    ["DriverAssigned", onLeg("idle", ""), "enroute"],
    ["DriverAssigned", onLeg("enroute"), "enroute"],
    ["DriverArrived", onLeg("enroute"), "enroute"],
    // The car's position can arrive before the trip event that says it was picked up.
    ["DriverArrived", onLeg("ontrip"), "ontrip"],
    ["DriverAssigned", onLeg("ontrip", "another-trip"), "enroute"],
    ["InProgress", undefined, "ontrip"],
    ["InProgress", onLeg("enroute"), "ontrip"],
    ["Completed", onLeg("ontrip"), "done"],
    ["Cancelled", undefined, "done"],
    ["NoDriverFound", undefined, "done"],
  ])("%s with driver %o is %s", (state, d, want) => {
    expect(tripPhase(trip("t1", { state }), d)).toBe(want);
  });
});

describe("tripDriver", () => {
  it("returns the assigned driver only once its position belongs to the trip", () => {
    const t = trip("t1", { state: "DriverAssigned", driverId: "d1" });
    const mine = driver({ status: "enroute", tripId: "t1" });
    expect(tripDriver(t, new Map([["d1", mine]]))).toBe(mine);
    expect(tripDriver(t, new Map([["d1", driver()]]))).toBeUndefined();
    expect(tripDriver(trip("t1"), new Map([["d1", mine]]))).toBeUndefined();
  });
});
