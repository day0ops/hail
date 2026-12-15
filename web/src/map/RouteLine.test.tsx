import { render } from "@testing-library/react";
import type { LineString } from "geojson";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { RouteLine } from "./RouteLine";

type Paint = Record<string, unknown>;

/** Just enough of a MapLibre map to record the route's layers and paint. */
class FakeMap {
  layers = new Map<string, Paint>();
  addSource = vi.fn();
  removeSource = vi.fn();
  getSource = () => ({ setData: vi.fn() });
  getStyle = () => ({});
  addLayer = (layer: { id: string; paint: Paint }) => {
    this.layers.set(layer.id, { ...layer.paint });
  };
  removeLayer = (id: string) => {
    this.layers.delete(id);
  };
  getLayer = (id: string) => this.layers.get(id);
  setPaintProperty = (id: string, key: string, value: unknown) => {
    const paint = this.layers.get(id)!;
    if (value === undefined) delete paint[key];
    else paint[key] = value;
  };
}

let map: FakeMap;
vi.mock("./MapView", () => ({ useMap: () => map }));

const geometry: LineString = { type: "LineString", coordinates: [[-122.39, 37.79], [-122.48, 37.76]] };

beforeEach(() => {
  map = new FakeMap();
});

describe("RouteLine", () => {
  it("draws a driven route solid, with its glow and dark casing", () => {
    render(<RouteLine geometry={geometry} accent="#5b4cf0" />);

    expect(map.layers.get("route-glow")).toMatchObject({ "line-color": "#5b4cf0", "line-opacity": 0.22 });
    expect(map.layers.get("route-casing")).toMatchObject({ "line-opacity": 0.9 });
    expect(map.layers.get("route-line")).toMatchObject({ "line-color": "#5b4cf0", "line-width": 5, "line-opacity": 1 });
    expect(map.layers.get("route-line")).not.toHaveProperty("line-dasharray");
  });

  it("draws a muted route dashed and faded, without the glow", () => {
    render(<RouteLine geometry={geometry} accent="#5b4cf0" muted />);

    expect(map.layers.get("route-glow")).toMatchObject({ "line-opacity": 0 });
    expect(map.layers.get("route-casing")).toMatchObject({ "line-opacity": 0.3 });
    expect(map.layers.get("route-line")).toMatchObject({ "line-opacity": 0.85, "line-dasharray": [1.6, 1.4] });
  });

  it("switches between the variants in place", () => {
    const { rerender } = render(<RouteLine geometry={geometry} accent="#5b4cf0" muted />);
    rerender(<RouteLine geometry={geometry} accent="#5b4cf0" />);

    expect(map.layers.get("route-glow")).toMatchObject({ "line-opacity": 0.22 });
    expect(map.layers.get("route-line")).not.toHaveProperty("line-dasharray");
  });
});
