import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { buildSoftStyle } from "../../map/style";
import { ACCENT, type Theme } from "../../theme/ThemeProvider";
import { driver, trip } from "./fixtures";
import type { FleetView } from "./fleetMotion";
import { useFleetAnimation } from "./useFleetAnimation";

/** Records what the animation does to the map. */
class FakeMap {
  sources = new Map<string, { setData: ReturnType<typeof vi.fn> }>();
  layers: { id: string; before?: string; paint: Record<string, unknown>; layout: Record<string, unknown> }[] = [];
  images: string[] = [];
  handlers = new Map<string, () => void>();
  removed = false;
  addSource = (id: string) => void this.sources.set(id, { setData: vi.fn(() => Promise.resolve()) });
  getSource = (id: string) => this.sources.get(id);
  removeSource = (id: string) => void this.sources.delete(id);
  addLayer = (l: { id: string; paint?: object; layout?: object }, before?: string) =>
    void this.layers.push({ id: l.id, before, paint: { ...l.paint }, layout: { ...l.layout } });
  getLayer = (id: string) => this.layers.find((l) => l.id === id);
  removeLayer = (id: string) => void (this.layers = this.layers.filter((l) => l.id !== id));
  addImage = (id: string) => void this.images.push(id);
  removeImage = (id: string) => void (this.images = this.images.filter((i) => i !== id));
  setPaintProperty = (id: string, k: string, v: unknown) => void (this.getLayer(id)!.paint[k] = v);
  setLayoutProperty = (id: string, k: string, v: unknown) => void (this.getLayer(id)!.layout[k] = v);
  getStyle = () => (this.removed ? undefined : {});
  on = (ev: string, cb: () => void) => void this.handlers.set(ev, cb);
  off = (ev: string) => void this.handlers.delete(ev);
}

let map: FakeMap;
vi.mock("../../map/MapView", () => ({ useMap: () => map }));
vi.mock("./carImages", async (importOriginal) => ({
  ...(await importOriginal<typeof import("./carImages")>()),
  loadCarImages: () => Promise.resolve([["car-idle", {}, 2]]),
}));

let frames: Map<number, FrameRequestCallback>;
let now: number;

/** Runs one display frame, ms after the last. */
function tick(ms: number) {
  now += ms;
  const due = [...frames.values()];
  frames.clear();
  due.forEach((cb) => cb(now));
}

const writes = (id = "fleet-cars") => map.sources.get(id)!.setData.mock.calls.length;

const fleet = (lng = -122.42): FleetView => ({
  trips: new Map([["t1", trip("t1")]]),
  drivers: new Map([["d1", driver({ lng })]]),
  legs: new Map(),
  snapshots: 1,
});

async function start(initial: { view: FleetView; theme: Theme } = { view: fleet(), theme: "night" }) {
  const hook = renderHook(({ view, theme }) => useFleetAnimation(view, theme), { initialProps: initial });
  await act(async () => {});
  return hook;
}

beforeEach(() => {
  map = new FakeMap();
  frames = new Map();
  now = 1000;
  let id = 0;
  vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => (frames.set(++id, cb), id));
  vi.stubGlobal("cancelAnimationFrame", (i: number) => frames.delete(i));
  vi.spyOn(performance, "now").mockImplementation(() => now);
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useFleetAnimation", () => {
  it("keeps everything but pins and cars under the road names", async () => {
    await start();
    expect(map.layers.map((l) => [l.id, l.before])).toEqual([
      ["fleet-leg-casing", "road-name"],
      ["fleet-leg-ontrip", "road-name"],
      ["fleet-leg-preview", "road-name"],
      ["fleet-leg-approach", "road-name"],
      ["fleet-dropoff", "road-name"],
      ["fleet-halo", "road-name"],
      ["fleet-rider", undefined],
      ["fleet-cars", undefined],
    ]);
  });

  it.each<Theme>(["night", "soft"])("draws each car and its guest's code even where they overlap, in %s", async (theme) => {
    await start({ view: fleet(), theme });
    const { layout } = map.getLayer("fleet-cars")!;
    expect(layout).toMatchObject({
      "icon-allow-overlap": true,
      "icon-ignore-placement": true,
      "text-field": ["get", "code"],
      "text-allow-overlap": true,
      "text-ignore-placement": true,
    });
    // The tiles proxy serves glyphs only for the fonts the map style names.
    expect(JSON.stringify(buildSoftStyle("http://x").layers)).toContain(JSON.stringify(layout["text-font"]));
  });

  it("writes the cars at most every 33 ms, and stops writing once nothing moves", async () => {
    await start();
    for (let i = 0; i < 12; i++) tick(1000 / 60);
    expect(writes()).toBe(6);
    for (let i = 0; i < 120; i++) tick(1000 / 60);
    const settled = writes();
    for (let i = 0; i < 60; i++) tick(1000 / 60);
    expect(writes()).toBe(settled);
  });

  it("resumes when a car moves", async () => {
    const { rerender } = await start();
    for (let i = 0; i < 120; i++) tick(1000 / 60);
    const settled = writes();
    rerender({ view: fleet(-122.4199), theme: "night" });
    tick(40);
    expect(writes()).toBe(settled + 1);
  });

  it("recolours in place on a theme change", async () => {
    const view = fleet();
    const { rerender } = await start({ view, theme: "night" });
    const before = [...map.layers];
    rerender({ view, theme: "soft" });
    expect(map.layers).toEqual(before);
    expect(JSON.stringify(map.getLayer("fleet-leg-ontrip")!.paint["line-color"])).toContain(ACCENT.soft);
    expect(JSON.stringify(map.getLayer("fleet-cars")!.layout["icon-image"])).toContain("car-soft");
  });

  it("stops the loop and takes its layers off the map on unmount", async () => {
    const { unmount } = await start();
    unmount();
    expect(frames.size).toBe(0);
    expect(map.layers).toEqual([]);
    expect(map.sources.size).toBe(0);
    expect(map.images).toEqual([]);
    expect(map.handlers.size).toBe(0);
  });

  it("stops the loop when the map is removed first, and leaves the dead map alone", async () => {
    const { unmount } = await start();
    map.removed = true;
    act(() => map.handlers.get("remove")!());
    expect(frames.size).toBe(0);
    const layers = map.layers.length;
    expect(unmount).not.toThrow();
    expect(map.layers).toHaveLength(layers);
  });
});
