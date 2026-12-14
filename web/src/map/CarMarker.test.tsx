import { render } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CarMarker } from "./CarMarker";

const marker = vi.hoisted(() => {
  const m = {
    el: document.createElement("div"),
    setLngLat: vi.fn(() => m),
    setRotation: vi.fn(() => m),
    addTo: vi.fn(() => m),
    remove: vi.fn(),
    getElement: () => m.el,
  };
  return m;
});
const animateTo = vi.hoisted(() => vi.fn(() => vi.fn()));

vi.mock("maplibre-gl", () => ({
  Marker: class {
    constructor() {
      return marker;
    }
  },
}));
const fakeMap = {};
vi.mock("./MapView", () => ({ useMap: () => fakeMap }));
vi.mock("./interpolate", async (orig) => ({ ...(await orig<typeof import("./interpolate")>()), animateTo }));

describe("CarMarker", () => {
  beforeEach(() => animateTo.mockClear());

  it("does not restart the glide when re-rendered with an equal position object", () => {
    const { rerender } = render(
      <CarMarker position={{ lng: 1, lat: 2 }} heading={90} status="enroute" accent="#5b4cf0" />,
    );
    expect(animateTo).toHaveBeenCalledTimes(1);

    rerender(<CarMarker position={{ lng: 1, lat: 2 }} heading={90} status="enroute" accent="#5b4cf0" />);
    expect(animateTo).toHaveBeenCalledTimes(1);

    rerender(<CarMarker position={{ lng: 1.001, lat: 2 }} heading={90} status="enroute" accent="#5b4cf0" />);
    expect(animateTo).toHaveBeenCalledTimes(2);
  });

  it("colours idle cars grey and active cars with the accent", () => {
    const { rerender } = render(<CarMarker position={{ lng: 1, lat: 2 }} heading={0} status="idle" accent="#5b4cf0" />);
    expect(marker.el.style.color).toBe("rgb(141, 138, 132)");
    rerender(<CarMarker position={{ lng: 1, lat: 2 }} heading={0} status="ontrip" accent="#5b4cf0" />);
    expect(marker.el.style.color).toBe("rgb(91, 76, 240)");
  });
});
