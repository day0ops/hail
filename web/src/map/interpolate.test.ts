import { afterEach, describe, expect, it, vi } from "vitest";
import { animateTo, interpolate, lerpHeading } from "./interpolate";

describe("lerpHeading", () => {
  it("goes through 0 from 350 to 10", () => {
    expect(lerpHeading(350, 10, 0.5)).toBeCloseTo(0, 6);
    expect(lerpHeading(350, 10, 0.25)).toBeCloseTo(355, 6);
  });

  it("goes the other way from 10 to 350", () => {
    expect(lerpHeading(10, 350, 0.5)).toBeCloseTo(0, 6);
  });

  it("normalizes out-of-range input", () => {
    expect(lerpHeading(-10, 370, 1)).toBeCloseTo(10, 6);
  });
});

describe("interpolate", () => {
  const a = { lng: 0, lat: 0, heading: 350 };
  const b = { lng: 10, lat: 20, heading: 10 };

  it("blends position linearly", () => {
    expect(interpolate(a, b, 0.5)).toMatchObject({ lng: 5, lat: 10 });
  });

  it("clamps t to [0, 1]", () => {
    expect(interpolate(a, b, -3)).toEqual(a);
    expect(interpolate(a, b, 7)).toEqual({ ...b, heading: 10 });
  });
});

describe("animateTo", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("ends exactly on the target and stops scheduling frames", () => {
    const frames: FrameRequestCallback[] = [];
    vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb));
    vi.stubGlobal("cancelAnimationFrame", vi.fn());
    const nowSpy = vi.spyOn(performance, "now").mockReturnValue(1000);
    const seen: number[] = [];
    animateTo({ lng: 0, lat: 0, heading: 0 }, { lng: 4, lat: 0, heading: 0 }, 1000, (p) => seen.push(p.lng));

    frames.shift()!(1500);
    frames.shift()!(2200);
    expect(seen).toEqual([2, 4]);
    expect(frames).toHaveLength(0);
    nowSpy.mockRestore();
  });
});
