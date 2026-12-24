import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DriverPosition, TripView } from "../../ride/types";
import { driver, trip } from "./fixtures";
import { GuestLabels } from "./GuestLabels";
import type { TripLegs } from "./useTripLegs";

const markers = vi.hoisted(() => [] as { at: [number, number]; offset: [number, number]; moves: number; removed: boolean }[]);

// The pin's distance from the top of the map, and what to call when the map moves.
const map = vi.hoisted(() => {
  const m = { pinY: 400, moved: () => {}, project: () => ({ x: 0, y: m.pinY }), on: (_: string, cb: () => void) => void (m.moved = cb), off: () => {} };
  return m;
});
vi.mock("../../map/MapView", () => ({ useMap: () => map }));
vi.mock("maplibre-gl", () => ({
  Marker: class {
    state = { at: [0, 0] as [number, number], offset: [0, 0] as [number, number], moves: 0, removed: false };
    element: HTMLElement;
    constructor({ element }: { element: HTMLElement }) {
      this.element = element;
      markers.push(this.state);
    }
    setLngLat(at: [number, number]) {
      this.state.at = at;
      return this;
    }
    getOffset() {
      return { x: this.state.offset[0], y: this.state.offset[1] };
    }
    setOffset(offset: [number, number]) {
      this.state.offset = offset;
      this.state.moves++;
      return this;
    }
    addTo() {
      document.body.append(this.element);
      return this;
    }
    remove() {
      this.state.removed = true;
      this.element.remove();
    }
  },
}));

const NOW = Date.parse("2026-12-24T10:00:06Z");
const requestedAt = "2026-12-24T10:00:00Z";

const labels = (trips: TripView[], drivers: Record<string, DriverPosition> = {}, legs: Record<string, TripLegs> = {}) => (
  <GuestLabels trips={new Map(trips.map((t) => [t.id, t]))} drivers={new Map(Object.entries(drivers))} legs={new Map(Object.entries(legs))} />
);

/** A guest's trip from the shared pickup, requested n seconds after the first. */
const guestTrip = (n: number, over: Partial<TripView> = {}) =>
  trip(`t${n}`, { guest: true, riderId: `000${n}91c0-aaaa`, requestedAt: `2026-12-24T10:00:0${n}Z`, ...over });
const names = () => text().map((t) => t!.split(" · ")[0]);
/** Every label, from the oldest request at the bottom of its stack upwards. */
const text = () => [...document.querySelectorAll(".console__guest")].map((el) => el.textContent);

beforeEach(() => {
  markers.length = 0;
  map.pinY = 400;
  vi.useFakeTimers({ now: NOW });
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("GuestLabels", () => {
  it("renders only guest trips", () => {
    render(labels([trip("t1", { guest: true, requestedAt }), trip("t2", { requestedAt })]));
    expect(text()).toEqual(["Guest 4F2A · searching 6 s"]);
  });

  it("counts the search up, then says it is still searching after 10 s", () => {
    render(labels([trip("t1", { guest: true, requestedAt })]));
    act(() => vi.advanceTimersByTime(3000));
    expect(text()).toEqual(["Guest 4F2A · searching 9 s"]);
    act(() => vi.advanceTimersByTime(1000));
    expect(text()).toEqual(["Guest 4F2A · still searching"]);
    expect(screen.getByText("still searching")).toHaveClass("console__guest-status--late");
  });

  it("never counts below zero when the server's clock is ahead", () => {
    render(labels([trip("t1", { guest: true, requestedAt: "2026-12-24T10:00:09Z" })]));
    expect(text()).toEqual(["Guest 4F2A · searching 0 s"]);
  });

  it("follows the driver to the pickup, then goes away once the guest is in the car", () => {
    const t = trip("t1", { guest: true, state: "DriverAssigned", driverId: "d1" });
    const { rerender } = render(labels([t]));
    expect(text()).toEqual(["Guest 4F2A · driver on the way"]);

    // About 880 m away at 20 m/s.
    rerender(labels([t], { d1: driver({ status: "enroute", tripId: "t1", speed: 20 }) }));
    expect(text()).toEqual(["Guest 4F2A · driver 44 sec away"]);
    // A stopped car publishes speed 0; the last countdown stays rather than flickering.
    rerender(labels([t], { d1: driver({ status: "enroute", tripId: "t1", speed: 0 }) }));
    expect(text()).toEqual(["Guest 4F2A · driver 44 sec away"]);

    rerender(labels([{ ...t, state: "DriverArrived" }]));
    expect(text()).toEqual(["Guest 4F2A · driver arrived"]);

    rerender(labels([{ ...t, state: "InProgress" }]));
    expect(text()).toEqual([]);
    expect(markers).toHaveLength(1);
    expect(markers[0]!.removed).toBe(true);
  });

  it("stacks guests who share a pickup, the oldest request at the bottom", () => {
    render(labels([guestTrip(2), guestTrip(1)]));
    expect(markers).toHaveLength(1);
    expect(text()).toEqual(["Guest 0001 · searching 5 s", "Guest 0002 · searching 4 s"]);
  });

  it("moves a stack that would reach past the top of the map down into view", () => {
    vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(120);
    render(labels([guestTrip(1)]));
    expect(markers[0]!.offset).toEqual([0, -20]);

    // 100 px of map above the pin has no room for the labels' 120 and the 8 px margin.
    map.pinY = 100;
    act(() => map.moved());
    expect(markers[0]!.offset).toEqual([0, 28]);

    // A pin panned out of view takes its labels along.
    map.pinY = -50;
    act(() => map.moved());
    expect(markers[0]!.offset).toEqual([0, 128]);
  });

  it("leaves a stack's offset alone while the map moves and it has room", () => {
    render(labels([guestTrip(1)]));
    map.pinY = 300;
    act(() => map.moved());
    act(() => map.moved());
    expect(markers[0]!.moves).toBe(1);
  });

  it("gives another pickup its own stack", () => {
    render(labels([guestTrip(1), guestTrip(2, { pickup: { lng: -122.42, lat: 37.77, label: "C" } })]));
    expect(markers.map((m) => m.at)).toEqual([
      [-122.41, 37.78],
      [-122.42, 37.77],
    ]);
  });

  it("shows at most 5 labels and counts the rest on top", () => {
    render(labels([1, 2, 3, 4, 5].map((n) => guestTrip(n))));
    expect(names()).toEqual(["Guest 0001", "Guest 0002", "Guest 0003", "Guest 0004", "Guest 0005"]);
    render(labels([1, 2, 3, 4, 5, 6, 7].map((n) => guestTrip(n))));
    expect(names().slice(5)).toEqual(["Guest 0001", "Guest 0002", "Guest 0003", "Guest 0004", "Guest 0005", "+2 more waiting"]);
  });

  it("closes the gap when a guest leaves the stack, without redrawing the others", () => {
    const trips = [1, 2, 3, 4, 5, 6].map((n) => guestTrip(n));
    const { rerender } = render(labels(trips));
    const third = screen.getByText("Guest 0003").parentElement;

    rerender(labels([trips[0]!, { ...trips[1]!, state: "InProgress" }, ...trips.slice(2)]));
    expect(names()).toEqual(["Guest 0001", "Guest 0003", "Guest 0004", "Guest 0005", "Guest 0006"]);
    expect(screen.getByText("Guest 0003").parentElement).toBe(third);
    expect(markers).toHaveLength(1);
    expect(markers[0]!.removed).toBe(false);
  });

  it("keeps its order and its place while drivers are assigned and routes load", () => {
    const [first, second] = [guestTrip(1), guestTrip(2)];
    const assigned = { ...second, state: "DriverAssigned" as const, driverId: "d2" };
    // The approach ends on the road, a few metres from the place itself.
    const approach = { approach: { type: "LineString" as const, coordinates: [[-122.42, 37.78], [-122.4103, 37.7801]] } };
    const { rerender } = render(labels([first, second]));
    // The updated trip comes first in the map.
    rerender(labels([assigned, first], {}, { t2: approach }));
    expect(text()).toEqual(["Guest 0001 · searching 5 s", "Guest 0002 · driver on the way"]);
    expect(markers).toHaveLength(1);
    expect(markers[0]!.at).toEqual([-122.4103, 37.7801]);

    rerender(labels([assigned, { ...first, state: "DriverAssigned", driverId: "d1" }], {}, { t2: approach }));
    expect(names()).toEqual(["Guest 0001", "Guest 0002"]);
    expect(markers).toHaveLength(1);
    expect(markers[0]!.at).toEqual([-122.4103, 37.7801]);
  });
});
