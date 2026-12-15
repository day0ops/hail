import { describe, expect, it } from "vitest";
import { deriveStage, type LocalState } from "./machine";
import type { RiderView, TripState, TripView } from "./types";

function view(state: TripState, id = "t1"): RiderView {
  return { trip: { id, state, version: 1 } as TripView };
}

const following: LocalState = { draft: "plan", followedTripId: "t1" };

describe("deriveStage", () => {
  it.each([
    ["Requested", "matching"],
    ["DriverAssigned", "arriving"],
    ["DriverArrived", "arrived"],
    ["InProgress", "inTrip"],
    ["Completed", "completed"],
    ["Cancelled", "cancelled"],
    ["NoDriverFound", "noDriver"],
  ] as const)("maps %s to %s for a followed trip", (state, stage) => {
    expect(deriveStage(view(state), following)).toBe(stage);
  });

  it("shows the local draft step when there is no trip", () => {
    expect(deriveStage(null, { draft: "plan" })).toBe("plan");
    expect(deriveStage({ trip: null }, { draft: "quote" })).toBe("quote");
  });

  it("follows a live trip this tab did not book, such as after a reload", () => {
    expect(deriveStage(view("InProgress", "t9"), { draft: "plan" })).toBe("inTrip");
  });

  it("does not greet a fresh visit with an old terminal trip", () => {
    expect(deriveStage(view("Completed", "old"), { draft: "plan" })).toBe("plan");
  });

  it("returns to plan on Book again after a completed ride", () => {
    const local: LocalState = { draft: "plan", followedTripId: "t1", dismissedTripId: "t1" };
    expect(deriveStage(view("Completed"), local)).toBe("plan");
  });

  it("goes straight to quote on Try again after no driver was found", () => {
    const local: LocalState = { draft: "quote", followedTripId: "t1", dismissedTripId: "t1" };
    expect(deriveStage(view("NoDriverFound"), local)).toBe("quote");
  });
});
