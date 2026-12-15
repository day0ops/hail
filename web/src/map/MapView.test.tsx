import { act, render } from "@testing-library/react";
import { StrictMode } from "react";
import { describe, expect, it, vi } from "vitest";
import { MapView, useMap } from "./MapView";

type MapState = { removed: boolean; load?: () => void; instance?: unknown };
const maps = vi.hoisted(() => [] as MapState[]);

vi.mock("maplibre-gl/dist/maplibre-gl-worker.mjs?url", () => ({ default: "/worker.mjs" }));
vi.mock("maplibre-gl/dist/maplibre-gl.css", () => ({}));
vi.mock("maplibre-gl", () => ({
  setWorkerUrl: vi.fn(),
  Map: class {
    state: MapState = { removed: false };
    touchZoomRotate = { disableRotation: vi.fn() };
    constructor() {
      this.state.instance = this;
      maps.push(this.state);
    }
    setPadding = vi.fn();
    on = vi.fn();
    once = (_: string, cb: () => void) => {
      this.state.load = cb;
    };
    easeTo = vi.fn();
    resize = vi.fn();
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
