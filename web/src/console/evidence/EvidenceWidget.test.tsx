import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { EvidenceView, Matching, ScenarioView } from "../api";
import { EvidenceWidget } from "./EvidenceWidget";
import { evidence, LOCKED, OPEN, probe, run, scenario } from "./fixtures";
import { NEW_RUN, type Run } from "./runs";

function show(s: ScenarioView, view?: EvidenceView, r: Run = run()) {
  return render(<EvidenceWidget scenario={s} evidence={view} run={r} />).container;
}

/** A tile's value cell, by its label. */
const stat = (label: string) => screen.getByText(label).nextElementSibling as HTMLElement;
const row = (name: string) => screen.getByText(name).closest("li")!;
const widths = (el: Element) => [...el.querySelectorAll<HTMLElement>(".split i")].map((i) => i.style.width);

describe("quotes", () => {
  const canary = scenario("pricing-canary", "quotes", 2);

  it("splits the quotes by version", () => {
    const el = show(canary, evidence({ quotes: { v1: 412, v2: 109 } }));
    expect(el).toHaveTextContent("v1 79% · 412");
    expect(el).toHaveTextContent("v2 21% · 109");
    expect(widths(el)).toEqual(["79%", "21%"]);
  });

  it("draws no split without quotes", () => {
    const el = show(canary, evidence());
    expect(el).toHaveTextContent("v1 - · 0");
    expect(el).toHaveTextContent("v2 - · 0");
    expect(el).not.toHaveTextContent(/NaN|%/);
    expect(widths(el)).toEqual([]);
  });

  it("shows before the scenario starts, as the split to compare with", () => {
    expect(show(scenario("pricing-canary", "quotes", 0), evidence({ quotes: { v1: 9, v2: 0 } }), NEW_RUN)).toHaveTextContent("v1 100% · 9");
  });
});

describe("quotesByTier", () => {
  it("labels each tier with the version that answers most of it", () => {
    show(scenario("identity-routing", "quotesByTier"), evidence({ quotesByTier: { beta: { v1: 0, v2: 40 }, standard: { v1: 300, v2: 0 } } }));
    expect(row("Beta")).toHaveTextContent("100% v2");
    expect(row("Standard")).toHaveTextContent("100% v1");
    expect(widths(row("Beta"))).toEqual(["0%", "100%"]);
  });

  it("shows - for a tier without quotes", () => {
    show(scenario("identity-routing", "quotesByTier"), evidence({ quotesByTier: { beta: { v1: 0, v2: 0 }, standard: { v1: 1, v2: 2 } } }));
    expect(row("Beta")).toHaveTextContent(/^Beta-$/);
    expect(row("Standard")).toHaveTextContent("67% v2");
  });
});

describe("mirror", () => {
  const mirror = scenario("dispatch-mirror", "mirror");

  it("compares the versions' ETAs and counts mirrored requests", () => {
    show(mirror, evidence({ mirror: { etaP50Seconds: { v1: 161, v2: 125 }, mirroredPerMinute: 36.2 } }));
    expect(stat("v1 pickup ETA p50")).toHaveTextContent("2m 41s");
    expect(stat("v2 pickup ETA p50")).toHaveTextContent("2m 05s");
    expect(stat("v2 pickup ETA p50")).toHaveClass("stat__value--ok");
    expect(stat("Requests mirrored to v2 / min (real assignments stay on v1)")).toHaveTextContent("36");
  });

  it("does not colour v2 when it is no faster", () => {
    show(mirror, evidence({ mirror: { etaP50Seconds: { v1: 120, v2: 119.8 }, mirroredPerMinute: 0 } }));
    expect(stat("v2 pickup ETA p50")).not.toHaveClass("stat__value--ok");
    expect(stat("Requests mirrored to v2 / min (real assignments stay on v1)")).toHaveTextContent("0");
  });

  it("shows - for what Prometheus does not have", () => {
    const el = show(mirror, evidence());
    expect([...el.querySelectorAll("dd")].map((dd) => dd.textContent)).toEqual(["-", "-", "-"]);
  });
});

describe("matching", () => {
  const values = (over: Partial<Matching> = {}) => evidence({ matching: { ...evidence().scenarios.matching, ...over } });
  const faults = scenario("fault-injection", "matching");
  const labels = (el: Element) => [...el.querySelectorAll("dt")].map((dt) => dt.textContent);

  it("marks values past the thresholds, not by colour alone", () => {
    const el = show(faults, values({ searching: 23, timeToMatchP50Ms: 12_400, matchFailuresPerMinute: 41, matchSuccessRate: 0.08 }));
    expect(labels(el)).toEqual(["Still searching", "Time to match p50", "Match failures / min", "Success rate"]);
    for (const [label, text] of [["Still searching", "23"], ["Time to match p50", "12.4 s"], ["Success rate", "8%"]] as const) {
      expect(stat(label)).toHaveTextContent(`${text} (past the threshold)`);
      expect(stat(label)).toHaveClass("stat__value--bad");
      expect(stat(label).querySelector("svg")).toBeInTheDocument();
    }
    expect(stat("Match failures / min")).toHaveTextContent(/^41$/);
  });

  it("is not past a threshold it only meets", () => {
    const el = show(faults, values({ searching: 0, timeToMatchP50Ms: 10_000, matchSuccessRate: 0.9 }));
    expect(el.querySelector(".stat__value--bad, .stat__value--ok")).toBeNull();
  });

  const reverted = scenario("fault-injection", "matching", 0);

  it("says recovered after the revert, only for values seen past their threshold", () => {
    show(reverted, values({ timeToMatchP50Ms: 380, matchSuccessRate: 1 }), run({ on: false, bad: ["searching"] }));
    expect(stat("Still searching")).toHaveTextContent("0 (recovered)");
    expect(stat("Still searching")).toHaveClass("stat__value--ok");
    expect(stat("Time to match p50")).toHaveTextContent(/^380 ms$/);
    expect(stat("Success rate")).toHaveTextContent(/^100%$/);
  });

  it("does not say recovered while the fault is still on", () => {
    show(faults, values(), run({ bad: ["searching"] }));
    expect(stat("Still searching")).toHaveTextContent(/^0$/);
  });

  it("says recovered once resilience's retries hide the broken replica", () => {
    show(scenario("resilience", "matching", 2), values({ matchSuccessRate: 0.996 }), run({ bad: ["successRate"] }));
    expect(stat("Success rate")).toHaveTextContent("99.6% (recovered)");
  });

  it("does not call an unknown value recovered", () => {
    show(reverted, values(), run({ on: false, bad: ["timeToMatch", "successRate"] }));
    expect(stat("Time to match p50")).toHaveTextContent(/^-$/);
    expect(stat("Success rate")).toHaveTextContent(/^-$/);
  });

  it("shows resilience the same values until its retries are on", () => {
    expect(labels(show(scenario("resilience", "matching", 1), values()))).toContain("Still searching");
  });

  it("swaps in retries and ejections at resilience step 2", () => {
    const el = show(scenario("resilience", "matching", 2), values({ matchSuccessRate: 0.996, timeToMatchP50Ms: 380, retriesPerMinute: 27.3, ejectionsActive: 1 }));
    expect(labels(el)).toEqual(["Success rate", "Time to match p50", "Retries / min", "Pods ejected"]);
    expect([...el.querySelectorAll("dd")].map((dd) => dd.textContent)).toEqual(["99.6%", "380 ms", "27", "1"]);
  });

  it("keeps the four values at fault injection step 2", () => {
    expect(labels(show(scenario("fault-injection", "matching", 2), values()))).toContain("Match failures / min");
  });
});

describe("probes", () => {
  const zeroTrust = scenario("zero-trust", "probes", 3);
  const NAMES = ["Read a stranger's ride history", "Complete a rider's trip", "Dump rider events from NATS"];

  it("strikes the first result through next to the current one", () => {
    show(zeroTrust, evidence({ probes: LOCKED }), run({ first: OPEN }));
    expect(NAMES.map((n) => row(n).querySelector("s")?.textContent)).toEqual(["200", "200", "5 events"]);
    expect(NAMES.map((n) => row(n).querySelector(".evidence__chip")?.textContent)).toEqual(["Blocked: 403 RBAC", "Blocked: 403 RBAC", "Blocked: L4 reset"]);
  });

  it("strikes nothing through while the outcome is the same, or the first result is unknown", () => {
    const { unmount } = render(<EvidenceWidget scenario={zeroTrust} evidence={evidence({ probes: OPEN })} run={run({ first: OPEN })} />);
    expect(document.querySelector("s")).toBeNull();
    expect(row(NAMES[0]!)).toHaveTextContent("Got through: 200");
    unmount();
    show(zeroTrust, evidence({ probes: LOCKED }));
    expect(document.querySelector("s")).toBeNull();
  });

  it("says connected, 0 events when the NATS dump read nothing, not blocked", () => {
    show(zeroTrust, evidence({ probes: { "nats-dump": probe("nats-dump", "allowed", "read 0 trip events and 0 driver positions in 10s") } }));
    expect(row(NAMES[2]!)).toHaveTextContent("connected, 0 events");
    expect(row(NAMES[2]!)).not.toHaveTextContent(/blocked/i);
  });

  it("does not present a probe that failed as blocked", () => {
    show(zeroTrust, evidence({ probes: { "trip-complete": probe("trip-complete", "error", "no in-progress simulated trip") } }), run({ first: OPEN }));
    expect(row(NAMES[1]!).querySelector(".evidence__chip")).toHaveTextContent(/^Error$/);
    expect(row(NAMES[1]!).querySelector(".evidence__chip")).toHaveAttribute("title", "no in-progress simulated trip");
    expect(row(NAMES[1]!).querySelector("s")).toBeNull();
  });

  it("shows - for a probe that has not run, and for the last run's results", () => {
    const before = { "history-forge": LOCKED["history-forge"].at };
    show(zeroTrust, evidence({ probes: { "history-forge": LOCKED["history-forge"] } }), run({ before }));
    expect(NAMES.map((n) => row(n).querySelector(".evidence__chip")?.textContent)).toEqual(["-", "-", "-"]);
  });

  it("is hidden until the scenario starts", () => {
    expect(show(scenario("zero-trust", "probes", 0), evidence({ probes: LOCKED }), NEW_RUN)).toBeEmptyDOMElement();
  });
});

describe("egress", () => {
  const egress = scenario("egress-control", "egress", 3);
  const DENIED = probe("exfil", "denied", "403 RBAC: access denied");

  it("shows the blocked upload next to payments still going out", () => {
    show(egress, evidence({ egress: { capturesPerMinute: 31, exfil: DENIED } }), run({ first: { exfil: probe("exfil", "allowed", "200 OK") } }));
    expect(row("Exfiltrate to exfil.example").querySelector("s")).toHaveTextContent("200");
    expect(row("Exfiltrate to exfil.example")).toHaveTextContent("403 RBAC");
    expect(row("Payments to api.paystub.example")).toHaveTextContent("31 / min");
    expect(row("Payments to api.paystub.example").querySelector(".evidence__chip")).toHaveClass("evidence__chip--ok");
  });

  it("shows no payments as 0, without the ok colour", () => {
    show(egress, evidence());
    expect(row("Exfiltrate to exfil.example").querySelector(".evidence__chip")).toHaveTextContent(/^-$/);
    expect(row("Payments to api.paystub.example").querySelector(".evidence__chip")).toHaveTextContent(/^0 \/ min$/);
    expect(row("Payments to api.paystub.example").querySelector(".evidence__chip")).not.toHaveClass("evidence__chip--ok");
  });
});

describe("replay", () => {
  const replay = scenario("replay", "replay");
  const lastReplay = { replayed: 18402, total: 18402, durationMs: 1900, pod: "query-service-x", at: "2026-12-24T10:00:00Z" };

  it("shows the rebuild while it runs, not the last replay", () => {
    const el = show(replay, evidence({ replay: { rebuilding: true, lastReplay } }));
    expect(el).toHaveTextContent("Rebuilding read model…");
    expect(el).not.toHaveTextContent("18,402");
  });

  it("shows what was replayed and how long it took", () => {
    const el = show(replay, evidence({ replay: { rebuilding: false, lastReplay } }));
    expect(el).not.toHaveTextContent("Rebuilding");
    expect(stat("Events replayed")).toHaveTextContent("18,402");
    expect(stat("Took")).toHaveTextContent("1.9 s (complete)");
  });

  it("does not call a partial replay complete", () => {
    show(replay, evidence({ replay: { rebuilding: false, lastReplay: { ...lastReplay, replayed: 18000 } } }));
    expect(stat("Events replayed")).toHaveTextContent("18,000 of 18,402");
    expect(stat("Took")).toHaveTextContent(/^1\.9 s$/);
  });

  it.each([
    ["there is no replay", null, run()],
    ["the last replay is from before this run", lastReplay, run({ before: { replay: lastReplay.at } })],
  ])("shows - when %s", (_, last, r) => {
    show(replay, evidence({ replay: { rebuilding: null, lastReplay: last } }), r);
    expect(stat("Events replayed")).toHaveTextContent(/^-$/);
    expect(stat("Took")).toHaveTextContent(/^-$/);
  });
});

it.each([
  ["quotes", "pricing-canary"],
  ["quotesByTier", "identity-routing"],
  ["mirror", "dispatch-mirror"],
  ["matching", "fault-injection"],
  ["probes", "zero-trust"],
  ["egress", "egress-control"],
  ["replay", "replay"],
])("shows %s without numbers, and says so, when there is no current answer", (name, scenarioName) => {
  const el = show(scenario(scenarioName, name), undefined);
  expect(el).toHaveTextContent("No live numbers, retrying…");
  expect(el).not.toHaveTextContent(/\d+%|NaN|undefined|null/);
  expect(el).toHaveTextContent("-");
});

it("shows nothing for evidence this console does not know", () => {
  expect(show(scenario("rate-limit", "limits"), evidence())).toBeEmptyDOMElement();
});
