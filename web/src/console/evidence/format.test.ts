import { describe, expect, it } from "vitest";
import { formatCount, formatDuration, formatEta, formatRate, probeLabel, splitPercent } from "./format";
import { LOCKED, OPEN, probe } from "./fixtures";

describe("splitPercent", () => {
  it.each([
    [412, 109, { v1: 79, v2: 21 }],
    [1, 1, { v1: 50, v2: 50 }],
    [2, 1, { v1: 67, v2: 33 }],
    [0, 9, { v1: 0, v2: 100 }],
    [9, 0, { v1: 100, v2: 0 }],
  ])("splits %i and %i", (v1, v2, want) => expect(splitPercent({ v1, v2 })).toEqual(want));

  it("never rounds a version that did answer down to 0%", () => {
    expect(splitPercent({ v1: 999, v2: 1 })).toEqual({ v1: 99, v2: 1 });
    expect(splitPercent({ v1: 1, v2: 999 })).toEqual({ v1: 1, v2: 99 });
  });

  it("always adds up to 100", () => {
    for (let v1 = 0; v1 <= 40; v1++) {
      for (let v2 = v1 === 0 ? 1 : 0; v2 <= 40; v2++) {
        const split = splitPercent({ v1, v2 })!;
        expect(split.v1 + split.v2).toBe(100);
      }
    }
  });

  it("is unknown without quotes", () => expect(splitPercent({ v1: 0, v2: 0 })).toBeNull());
});

describe("numbers", () => {
  it.each([
    [null, "-"],
    [undefined, "-"],
    [0, "0"],
    [0.4, "<1"],
    [26.7, "27"],
    [18402, "18,402"],
  ])("formats the count %s as %s", (n, want) => expect(formatCount(n)).toBe(want));

  it.each([
    [null, "-"],
    [0, "0 ms"],
    [380, "380 ms"],
    [1900, "1.9 s"],
    [12400, "12.4 s"],
  ])("formats %s ms as %s", (ms, want) => expect(formatDuration(ms)).toBe(want));

  it.each([
    [null, "-"],
    [161, "2m 41s"],
    [125.2, "2m 05s"],
    [119.7, "2m 00s"],
    [42, "42s"],
  ])("formats an ETA of %s s as %s", (s, want) => expect(formatEta(s)).toBe(want));

  it.each([
    [null, "-"],
    [0, "0%"],
    [0.08, "8%"],
    [0.57, "57%"],
    [0.996, "99.6%"],
    [0.9996, "99.9%"],
    [0.8999, "89.9%"],
    [1, "100%"],
  ])("formats the rate %s as %s", (r, want) => expect(formatRate(r)).toBe(want));
});

describe("probeLabel", () => {
  it.each([
    [OPEN["history-forge"], "200"],
    [OPEN["nats-dump"], "5 events"],
    [probe("nats-dump", "allowed", "read 1 trip events and 41 driver positions in 10s"), "1 event"],
    [probe("nats-dump", "allowed", "read 0 trip events and 0 driver positions in 10s"), "connected, 0 events"],
    [LOCKED["trip-complete"], "403 RBAC"],
    [LOCKED["nats-dump"], "L4 reset"],
    [probe("exfil", "denied", "403 Forbidden"), "403"],
    [probe("history-forge", "error", "503 upstream connect error"), "Error 503"],
    [probe("trip-complete", "error", "no in-progress simulated trip"), "Error"],
  ])("reads %o", (result, want) => expect(probeLabel(result)).toBe(want));
});
