import { act, render } from "@testing-library/react";
import { StrictMode } from "react";
import { describe, expect, it, vi } from "vitest";
import { KeepInView } from "./KeepInView";
import { MapView, useMap } from "./MapView";

type MapState = { removed: boolean; options?: Record<string, unknown>; load?: () => void; instance?: unknown };
const maps = vi.hoisted(() => [] as MapState[]);

vi.mock("maplibre-gl/dist/maplibre-gl-worker.mjs?url", () => ({ default: "/worker.mjs" }));
vi.mock("maplibre-gl/dist/maplibre-gl.css", () => ({}));
vi.mock("maplibre-gl", () => ({
  setWorkerUrl: vi.fn(),
  LngLatBounds: class {
    extend = vi.fn();
  },
  Map: class {
    state: MapState = { removed: false };
    touchZoomRotate = { disableRotation: vi.fn() };
    constructor(options: Record<string, unknown>) {
      this.state.options = options;
      this.state.instance = this;
      maps.push(this.state);
    }
    setPadding = vi.fn();
    on = vi.fn();
    once = (event: string, cb: () => void) => {
      if (event === "load") this.state.load = cb;
    };
    easeTo = vi.fn();
    fitBounds = vi.fn();
    resize = vi.fn();
    isMoving = () => false;
    // A 400 x 800 phone map; every point projects near its bottom edge.
    getContainer = () => ({ clientWidth: 400, clientHeight: 800 });
    getPadding = () => ({ top: 64, right: 64, bottom: 64, left: 64 });
    project = () => ({ x: 200, y: 790 });
    remove = () => {
      this.state.removed = true;
    };
  },
}));

describe("MapView under StrictMode", () => {
  it("removes the discarded first map and keeps exactly one live map", () => {
    const { unmount } = render(
      <StrictMode>
        <MapView />
      </StrictMode>,
    );
    expect(maps.length).toBeGreaterThanOrEqual(2);
    expect(maps.filter((m) => !m.removed)).toHaveLength(1);
    unmount();
    expect(maps.every((m) => m.removed)).toBe(true);
  });
});

describe("MapView opening view", () => {
  it("opens on San Francisco, or fitted to the bounds it is given", () => {
    maps.length = 0;
    const bounds: [[number, number], [number, number]] = [[-122.5, 37.7], [-122.3, 37.8]];
    render(<MapView />);
    render(<MapView opening={{ bounds, padding: 24 }} allDrivableRoads />);
    const [plain, fitted] = maps.map((m) => m.options!);
    expect(plain).toMatchObject({ zoom: 12 });
    expect(plain).not.toHaveProperty("bounds");
    expect(fitted).toMatchObject({ bounds, fitBoundsOptions: { padding: 24 } });
    expect(JSON.stringify(plain!.style)).not.toContain("drivable");
    expect(JSON.stringify(fitted!.style)).toContain("road-drivable-service");
  });
});

function Probe({ onMap }: { onMap: (map: unknown) => void }) {
  const map = useMap();
  onMap(map);
  return null;
}

describe("MapView load guard", () => {
  it("ignores a load event from a disposed map and never throws after unmount", () => {
    maps.length = 0;
    const seen = { map: null as unknown };
    const onMap = (m: unknown) => {
      seen.map = m;
    };
    const { unmount } = render(
      <StrictMode>
        <MapView>
          <Probe onMap={onMap} />
        </MapView>
      </StrictMode>,
    );
    const discarded = maps.find((m) => m.removed)!;
    const live = maps.find((m) => !m.removed)!;

    act(() => discarded.load!());
    expect(seen.map).toBeNull();

    act(() => live.load!());
    expect(seen.map).toBe(live.instance);

    unmount();
    expect(() => act(() => maps.forEach((m) => m.load!()))).not.toThrow();
  });
});

describe("KeepInView", () => {
  it("stays quiet while the overlays leave no room to fit, then reports a car out of view", () => {
    maps.length = 0;
    const onLeave = vi.fn();
    const fit = { key: "trip", points: [{ lng: -122.4, lat: 37.79 }] };
    const view = (bottom: number, lat: number) => (
      <MapView padding={{ bottom }} fit={fit}>
        <KeepInView position={{ lng: -122.4, lat }} onLeave={onLeave} />
      </MapView>
    );
    const { rerender, unmount } = render(view(700, 37.79));
    const map = maps[0]!;
    act(() => map.load!());
    rerender(view(700, 37.791));
    expect(onLeave).not.toHaveBeenCalled();

    rerender(view(200, 37.791));
    expect((map.instance as { fitBounds: ReturnType<typeof vi.fn> }).fitBounds).toHaveBeenCalled();
    rerender(view(200, 37.792));
    expect(onLeave).toHaveBeenCalled();
    unmount();
  });
});
