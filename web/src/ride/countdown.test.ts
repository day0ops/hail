import { describe, expect, it } from "vitest";
import {
  formatCountdown,
  formatDistance,
  haversineMeters,
  lineMeters,
  legProgress,
  legSpeed,
  remainingAlong,
  remainingLine,
  remainingSeconds,
  simulatedLegSeconds,
} from "./countdown";

describe("remainingSeconds", () => {
  it("divides the remaining route by the simulated speed", () => {
    expect(remainingSeconds(500, 10)).toBe(50);
    expect(remainingSeconds(251, 12.5)).toBe(21);
  });

  it("is never negative", () => {
    expect(remainingSeconds(-30, 10)).toBe(0);
    expect(remainingSeconds(0, 10)).toBe(0);
  });

  it("is null when the speed is zero or not a finite positive number, so callers show the last value", () => {
    expect(remainingSeconds(500, 0)).toBeNull();
    expect(remainingSeconds(400, Number.NaN)).toBeNull();
    expect(remainingSeconds(400, -5)).toBeNull();
  });
});

describe("simulatedLegSeconds", () => {
  it("matches the simulator's targets inside the speed clamp", () => {
    expect(simulatedLegSeconds(1200, "trip")).toBe(60);
    expect(simulatedLegSeconds(300, "pickup")).toBe(20);
  });

  it("exposes the paced speed", () => {
    expect(legSpeed(1200, "trip")).toBe(20);
    expect(legSpeed(10_000, "pickup")).toBe(25);
  });

  it("takes longer at the speed cap and shorter at the floor", () => {
    expect(simulatedLegSeconds(3000, "pickup")).toBe(120);
    expect(simulatedLegSeconds(40, "trip")).toBe(10);
  });
});

describe("remainingAlong", () => {
  // Three points due north, about 111 m apart.
  const line = [
    [-122.4, 37.79],
    [-122.4, 37.791],
    [-122.4, 37.792],
  ];
  const total = lineMeters(line);

  it("is the whole line at the start and zero at the end", () => {
    expect(remainingAlong(line, { lng: -122.4, lat: 37.79 })).toBeCloseTo(total, 3);
    expect(remainingAlong(line, { lng: -122.4, lat: 37.792 })).toBeCloseTo(0, 3);
  });

  it("projects an off-line point onto the nearest segment", () => {
    const half = remainingAlong(line, { lng: -122.3999, lat: 37.7915 });
    expect(half).toBeCloseTo(haversineMeters({ lng: -122.4, lat: 37.7915 }, { lng: -122.4, lat: 37.792 }), 0);
  });

  it("trims the line to what is still ahead", () => {
    expect(remainingLine(line, { lng: -122.3999, lat: 37.7915 })).toEqual([
      [-122.4, 37.7915],
      [-122.4, 37.792],
    ]);
  });

  it("handles a degenerate line", () => {
    expect(remainingAlong([[-122.4, 37.79]], { lng: -122.4, lat: 37.79 })).toBe(0);
  });
});

describe("formatting", () => {
  it("formats countdowns and distances", () => {
    expect(formatCountdown(45.2)).toBe("45 sec");
    expect(formatCountdown(61)).toBe("1 min");
    expect(formatCountdown(150)).toBe("3 min");
    expect(formatDistance(0)).toBe("0 ft");
    expect(formatDistance(107)).toBe("350 ft");
    expect(formatDistance(161)).toBe("0.1 mi");
    expect(formatDistance(1127)).toBe("0.7 mi");
    expect(formatDistance(10_600)).toBe("6.6 mi");
    expect(formatDistance(17_000)).toBe("11 mi");
  });
});

describe("legProgress", () => {
  const route = [
    [-122.4, 37.79],
    [-122.4, 37.8],
  ];
  const total = lineMeters(route);
  const at = (lat: number, speed: number, status: "idle" | "enroute" | "ontrip" = "enroute") =>
    ({ lng: -122.4, lat, speed, status, heading: 0 }) as never;

  it("is empty until the driver is known", () => {
    expect(legProgress(undefined, { lng: -122.4, lat: 37.8 }, route, "pickup")).toEqual({ fraction: 0 });
  });

  it("uses the reported speed while the driver moves on the leg", () => {
    const p = legProgress(at(37.795, 10), { lng: -122.4, lat: 37.8 }, route, "pickup");
    expect(p.fraction).toBeCloseTo(0.5, 2);
    expect(p.seconds).toBe(Math.ceil(total / 2 / 10));
  });

  it("leaves seconds undefined when the driver reports speed 0, so the panel keeps its last value", () => {
    const p = legProgress(at(37.79, 0), { lng: -122.4, lat: 37.8 }, route, "pickup");
    expect(p.seconds).toBeUndefined();
    expect(p.meters).toBeCloseTo(total, 3);
  });

  it.each([
    ["idle", "pickup"],
    ["ontrip", "pickup"],
    ["enroute", "trip"],
  ] as const)("ignores the speed of an %s driver on the %s leg", (status, leg) => {
    // A cruising car's last position can arrive just after it is assigned.
    const p = legProgress(at(37.795, 10, status), { lng: -122.4, lat: 37.8 }, route, leg);
    expect(p.seconds).toBeUndefined();
    expect(p.meters).toBeCloseTo(total / 2, 0);
  });

  it("falls back to straight-line distance before the route loads", () => {
    const p = legProgress(at(37.79, 10, "ontrip"), { lng: -122.4, lat: 37.8 }, null, "trip");
    expect(p.meters).toBeCloseTo(total, 3);
    expect(p.seconds).toBe(Math.ceil(total / 10));
    expect(p.fraction).toBe(0);
  });
});
