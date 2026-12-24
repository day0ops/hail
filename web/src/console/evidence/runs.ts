import { useState } from "react";
import type { EvidenceView, Matching, ProbeResult, ScenarioView } from "../api";

/** The matching values with a threshold. */
export type Threshold = "searching" | "timeToMatch" | "successRate";

/** When each last result was made: by probe name, and "replay". */
type Stamps = Record<string, string>;

/**
 * What the console remembers about one scenario between polls. ops-api keeps
 * only the latest results, and keeps them after a revert.
 */
export interface Run {
  /** Active, or being started. */
  on: boolean;
  /** The results already there before it started; null when unknown, such as after a page load mid-run. */
  before: Stamps | null;
  /** Each probe's first result since it started. */
  first: Record<string, ProbeResult>;
  /** Values seen past their threshold since it last started. Kept through a revert: injected faults recover only then. */
  bad: Threshold[];
}

/** Every scenario's Run, by scenario name. */
export type Runs = Record<string, Run>;

/** The Run of a scenario that has not started. */
export const NEW_RUN: Run = { on: false, before: null, first: {}, bad: [] };

/** The matching values that are past their threshold now. */
export function pastThreshold({ searching, timeToMatchP50Ms, matchSuccessRate }: Matching): Threshold[] {
  const past: Threshold[] = [];
  if (searching > 0) past.push("searching");
  if (timeToMatchP50Ms !== null && timeToMatchP50Ms > 10_000) past.push("timeToMatch");
  if (matchSuccessRate !== null && matchSuccessRate < 0.9) past.push("successRate");
  return past;
}

/** False for a result left over from before the scenario started. */
export function fromThisRun(run: Run, name: string, at: string): boolean {
  return run.before?.[name] !== at;
}

function stamps(evidence: EvidenceView | undefined): Stamps | null {
  if (!evidence) return null;
  const { probes, replay } = evidence.scenarios;
  const all: Stamps = Object.fromEntries(Object.values(probes).map((p) => [p.probe, p.at]));
  if (replay.lastReplay) all.replay = replay.lastReplay.at;
  return all;
}

function enter(prev: Run | undefined, on: boolean, starting: boolean, evidence: EvidenceView | undefined): Run {
  if (!on) return { ...NEW_RUN, before: stamps(evidence), bad: prev?.bad ?? [] };
  // Started from another tab, this run's first results can be in before its step is.
  return { ...NEW_RUN, on, before: starting ? stamps(evidence) : (prev?.before ?? null) };
}

function observe(run: Run, scenario: ScenarioView, { scenarios }: EvidenceView): Run {
  const first = { ...run.first };
  if (run.before) {
    for (const p of Object.values(scenarios.probes)) {
      if (!first[p.probe] && p.outcome !== "error" && fromThisRun(run, p.probe, p.at)) first[p.probe] = p;
    }
  }
  const past = scenario.evidence === "matching" ? pastThreshold(scenarios.matching) : [];
  const bad = [...new Set([...run.bad, ...past])];
  const changed = Object.keys(first).length > Object.keys(run.first).length || bad.length > run.bad.length;
  return changed ? { ...run, first, bad } : run;
}

/**
 * Folds one look at the scenarios and the evidence into runs, returning runs
 * itself if nothing changed. starting names the scenario whose first step is
 * being applied; evidence is undefined while there is no current answer.
 */
export function advance(runs: Runs, scenarios: ScenarioView[], starting: string | undefined, evidence: EvidenceView | undefined): Runs {
  const next: Runs = { ...runs };
  let changed = false;
  for (const scenario of scenarios) {
    const { name, currentStep } = scenario;
    const prev = runs[name];
    const on = currentStep !== 0 || starting === name;
    let run = prev?.on === on ? prev : enter(prev, on, starting === name, evidence);
    if (on && evidence) run = observe(run, scenario, evidence);
    if (run === prev) continue;
    next[name] = run;
    changed = true;
  }
  return changed ? next : runs;
}

/** Every scenario's Run, for as long as the caller stays mounted. */
export function useRuns(scenarios: ScenarioView[], starting: string | undefined, evidence: EvidenceView | undefined): Runs {
  const [runs, setRuns] = useState<Runs>({});
  const next = advance(runs, scenarios, starting, evidence);
  if (next !== runs) setRuns(next);
  return next;
}
