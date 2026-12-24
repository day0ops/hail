import { describe, expect, it } from "vitest";
import type { EvidenceView, ScenarioView } from "../api";
import { evidence, LOCKED, OPEN, scenario } from "./fixtures";
import { advance, fromThisRun, type Runs } from "./runs";

const at = (step: number) => [scenario("zero-trust", "probes", step)];
const probes = (p: EvidenceView["scenarios"]["probes"]) => evidence({ probes: p });
const LATER_OPEN = { ...OPEN, "history-forge": { ...OPEN["history-forge"], at: "2026-12-24T10:05:00Z" } };

type Seen = [ScenarioView[], string | undefined, EvidenceView | undefined];
const play = (...seen: Seen[]): Runs => seen.reduce<Runs>((runs, args) => advance(runs, ...args), {});

describe("the first probe result", () => {
  it("is the first one of the run, however often the probes run again", () => {
    const runs = play([at(0), undefined, probes({})], [at(0), "zero-trust", probes({})], [at(0), "zero-trust", probes(OPEN)], [at(3), undefined, probes(LOCKED)]);
    expect(runs["zero-trust"]!.first).toEqual(OPEN);
  });

  it("is unknown when the page loaded with the scenario active", () => {
    expect(play([at(1), undefined, probes(OPEN)], [at(3), undefined, probes(LOCKED)])["zero-trust"]!.first).toEqual({});
  });

  it("is forgotten on a revert, and the old run's results never count for the next", () => {
    const reverted: Seen[] = [
      [at(0), undefined, probes({})],
      [at(1), undefined, probes(OPEN)],
      [at(3), undefined, probes(LOCKED)],
      [at(0), undefined, probes(LOCKED)],
    ];
    expect(play(...reverted)["zero-trust"]!.first).toEqual({});

    const starting = play(...reverted, [at(0), "zero-trust", probes(LOCKED)]);
    expect(starting["zero-trust"]!.first).toEqual({});
    expect(fromThisRun(starting["zero-trust"]!, "history-forge", LOCKED["history-forge"].at)).toBe(false);

    const history = LATER_OPEN["history-forge"];
    const next = advance(starting, at(0), "zero-trust", probes({ ...LOCKED, "history-forge": history }));
    expect(next["zero-trust"]!.first).toEqual({ "history-forge": history });
  });

  it("is kept when another tab starts the scenario and its results arrive before its step does", () => {
    const runs = play([at(0), undefined, probes(LOCKED)], [at(0), undefined, probes(LATER_OPEN)], [at(1), undefined, probes(LATER_OPEN)]);
    expect(runs["zero-trust"]!.first).toEqual(LATER_OPEN);
  });

  it("skips a probe that failed to run", () => {
    const failed = { "history-forge": { ...OPEN["history-forge"], outcome: "error" as const } };
    expect(play([at(0), undefined, probes({})], [at(1), undefined, probes(failed)])["zero-trust"]!.first).toEqual({});
  });

  it("is unknown when the evidence was failing as the scenario started", () => {
    const runs = play([at(0), undefined, probes({})], [at(0), "zero-trust", undefined], [at(1), undefined, probes(LOCKED)]);
    expect(runs["zero-trust"]!.first).toEqual({});
  });
});

describe("values seen past their threshold", () => {
  const faults = (step: number) => [scenario("fault-injection", "matching", step)];
  const matching = (searching: number, rate: number) =>
    evidence({ matching: { ...evidence().scenarios.matching, searching, matchSuccessRate: rate, timeToMatchP50Ms: 400 } });

  it("are remembered through the revert, which is when faults recover, and cleared by the next start", () => {
    const reverted = play([faults(0), undefined, matching(0, 1)], [faults(1), undefined, matching(4, 0.1)], [faults(0), undefined, matching(0, 1)]);
    expect(reverted["fault-injection"]!.bad).toEqual(["searching", "successRate"]);
    expect(advance(reverted, faults(0), "fault-injection", matching(0, 1))["fault-injection"]!.bad).toEqual([]);
  });

  it("do not count while the scenario is idle", () => {
    expect(play([faults(0), undefined, matching(4, 0.1)])["fault-injection"]!.bad).toEqual([]);
  });
});

it("returns the same object while nothing changes, so a poll does not re-render", () => {
  const runs = play([at(0), undefined, probes({})], [at(1), undefined, probes(OPEN)]);
  expect(advance(runs, at(1), undefined, probes(OPEN))).toBe(runs);
});
