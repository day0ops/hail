import type { EvidenceView, ProbeResult, ScenarioView } from "../api";
import { NEW_RUN, type Run } from "./runs";

/** A probe result; at only has to differ between results. */
export const probe = (name: string, outcome: ProbeResult["outcome"], detail: string, at = "2026-12-24T10:00:00Z"): ProbeResult => ({
  probe: name,
  outcome,
  detail,
  at,
});

/** The answers rogue gives, by probe, while the mesh is open. */
export const OPEN = {
  "history-forge": probe("history-forge", "allowed", "200 OK"),
  "trip-complete": probe("trip-complete", "allowed", "200 OK"),
  "nats-dump": probe("nats-dump", "allowed", "read 5 trip events and 41 driver positions in 2.3s"),
};

/** The same probes against the locked mesh. */
export const LOCKED = {
  "history-forge": probe("history-forge", "denied", "403 RBAC: access denied", "2026-12-24T10:01:00Z"),
  "trip-complete": probe("trip-complete", "denied", "403 RBAC: access denied", "2026-12-24T10:01:01Z"),
  "nats-dump": probe("nats-dump", "denied", "connection reset (L4)", "2026-12-24T10:01:02Z"),
};

type Scenarios = EvidenceView["scenarios"];

/** An evidence answer with no traffic and no Prometheus data, with parts replaced. */
export function evidence(over: Partial<Scenarios> = {}): EvidenceView {
  return {
    counters: { activeTrips: 8, drivers: 20, eventsPerSecond: 9 },
    tiles: { tripsPerMinute: 4, http4xxPerMinute: null, http5xxPerMinute: null },
    scenarios: {
      quotes: { v1: 0, v2: 0 },
      quotesByTier: { standard: { v1: 0, v2: 0 }, beta: { v1: 0, v2: 0 } },
      mirror: { etaP50Seconds: { v1: null, v2: null }, mirroredPerMinute: null },
      matching: {
        searching: 0,
        timeToMatchP50Ms: null,
        matchFailuresPerMinute: 0,
        matchSuccessRate: null,
        retriesPerMinute: null,
        ejectionsActive: null,
      },
      egress: { capturesPerMinute: 0, exfil: null },
      probes: {},
      replay: { rebuilding: false, lastReplay: null },
      ...over,
    },
  };
}

/** A scenario that shows the named evidence. */
export function scenario(name: string, evidenceName: string, currentStep = 1): ScenarioView {
  return { name, title: name, summary: "", evidence: evidenceName, currentStep, steps: [], excludes: [], blockedBy: [] };
}

/** A running scenario's memory, with parts replaced. */
export const run = (over: Partial<Run> = {}): Run => ({ ...NEW_RUN, on: true, ...over });
