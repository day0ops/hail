import type { ScenarioView, StepView } from "../api";

const route = (weight: number) => `kind: HTTPRoute\nmetadata:\n  name: scn-pricing-canary-${weight}\n`;

const step = (label: string, manifests = "", action?: string, verified = false): StepView => ({ label, manifests, action, verified });

function view(name: string, title: string, summary: string, steps: StepView[], over: Partial<ScenarioView> = {}): ScenarioView {
  return { name, title, summary, evidence: "quotes", currentStep: 0, steps, excludes: [], blockedBy: [], ...over };
}

/** The pricing canary: four manifest steps, excluded by identity routing. */
export const canary = (over?: Partial<ScenarioView>) =>
  view(
    "pricing-canary",
    "Pricing canary",
    "Shift fares to pricing v2 in steps",
    [0, 20, 50, 100].map((w) => step(`${w}%`, route(w))),
    { excludes: ["identity-routing"], ...over },
  );

/** Identity routing: one step, excluded by the canary. */
export const identity = (over?: Partial<ScenarioView>) =>
  view("identity-routing", "Identity routing", "Beta riders get pricing v2", [step("Beta riders to v2", "kind: HTTPRoute\n")], {
    evidence: "quotesByTier",
    excludes: ["pricing-canary"],
    ...over,
  });

/** Zero-trust: probes, policies, probes again. */
export const zeroTrust = (over?: Partial<ScenarioView>) =>
  view(
    "zero-trust",
    "Zero-trust lock-down",
    "Rogue pod attacks, lock down, attack again",
    [step("Attack (open)", "", "rogue-probe"), step("Lock down", "kind: AuthorizationPolicy\n", undefined, true), step("Attack again", "", "rogue-probe")],
    { evidence: "probes", ...over },
  );

/** Replay: one step that is only an action. */
export const replay = (over?: Partial<ScenarioView>) =>
  view("replay", "Replay read model", "Kill the query service and rebuild", [step("Kill query service", "", "kill-query-service")], { evidence: "replay", ...over });

/** Resilience: a step that is only an action, then one whose label already says "Apply". */
export const resilience = (over?: Partial<ScenarioView>) =>
  view("resilience", "Resilience", "Break one replica, then retries", [step("Break one replica", "", "chaos-on"), step("Apply retries", "kind: VirtualService\n")], {
    evidence: "matching",
    ...over,
  });
