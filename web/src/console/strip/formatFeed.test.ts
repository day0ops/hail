import { describe, expect, it } from "vitest";
import type { FeedItem, FeedPayload, ProbeResult, ScenarioView } from "../api";
import { probe } from "../evidence/fixtures";
import { zeroTrust } from "../rail/fixtures";
import { formatFeed } from "./formatFeed";

const AT = "2026-12-24T10:42:07.348912345Z";

const item = (payload: FeedPayload): FeedItem => ({ seq: 1, ...payload });
const text = (payload: FeedPayload, scenarios?: ScenarioView[]) =>
  formatFeed(item(payload), scenarios)
    .detail.map((p) => p.text)
    .join("");
const attack = (name: string, outcome: ProbeResult["outcome"], detail: string) => ({ kind: "probe", data: probe(name, outcome, detail) }) as const;
const domain = (type: string, guest = false, at = AT) =>
  ({ kind: "domain", data: { type, tripId: "8f2a41c0-1111-2222-3333-444455556666", guest, at } }) as const;
const step = (n: number, label: string) => ({ kind: "step", data: { scenario: "zero-trust", step: n, label, at: AT } }) as const;

describe("time", () => {
  it("is local, with padded milliseconds", () => {
    const local = new Date(2026, 11, 24, 9, 5, 3, 7);
    expect(formatFeed(item(domain("TripStarted", false, local.toISOString()))).time).toBe("09:05:03.007");
  });

  it("cuts the server's nanoseconds", () => {
    expect(formatFeed(item(domain("TripStarted"))).time).toMatch(/^\d\d:42:07\.348$/);
  });
});

describe("domain events", () => {
  it.each(["RideRequested", "DriverAssigned", "TripStarted", "TripCompleted", "PaymentFailed"])("shows %s with the short trip id", (type) => {
    const line = formatFeed(item(domain(type)));
    expect(line).toMatchObject({ type, tone: "domain", detail: [{ text: "trip 8f2a" }] });
  });

  it("marks a guest's trip", () => {
    expect(formatFeed(item(domain("RideRequested", true))).detail).toEqual([{ text: "trip 8f2a · " }, { text: "guest", tone: "guest" }]);
  });
});

describe("probes", () => {
  it.each([
    ["history-forge", "403 RBAC: access denied", "rogue → history-service · 403 RBAC from waypoint"],
    ["trip-complete", "403 RBAC: access denied", "rogue → trip-service · 403 RBAC from waypoint"],
    ["exfil", "403 RBAC: access denied", "rogue → exfil.example · 403 RBAC from waypoint"],
    ["nats-dump", "connection reset (L4)", "rogue → nats · L4 reset from ztunnel"],
  ])("names what denied %s", (name, detail, want) => {
    const payload = attack(name, "denied", detail);
    expect(formatFeed(item(payload))).toMatchObject({ type: "PROBE BLOCKED", tone: "danger" });
    expect(text(payload)).toBe(want);
  });

  it("names no source when the result does not show one", () => {
    // Without the RBAC body a 403 could be anyone's, and a waypoint can also cut a connection it carries.
    expect(text(attack("history-forge", "denied", "403 Forbidden"))).toBe("rogue → history-service · 403");
    expect(text(attack("history-forge", "denied", "connection reset (L4)"))).toBe("rogue → history-service · L4 reset");
    expect(text(attack("nats-dump", "denied", "something else"))).toBe("rogue → nats · Blocked");
  });

  it.each([
    ["history-forge", "200 OK", "rogue → history-service · 200"],
    ["nats-dump", "read 5 trip events and 41 driver positions in 2.3s", "rogue → nats · 5 events"],
  ])("shows %s getting through", (name, detail, want) => {
    const payload = attack(name, "allowed", detail);
    expect(formatFeed(item(payload))).toMatchObject({ type: "PROBE OK", tone: "pending" });
    expect(text(payload)).toBe(want);
  });

  it.each([
    ["409 conflict", "rogue → trip-service · HTTP 409, inconclusive"],
    ["dial tcp: i/o timeout", "rogue → trip-service · no result"],
  ])("shows a probe that did not work as an error, not as blocked: %s", (detail, want) => {
    const payload = attack("trip-complete", "error", detail);
    expect(formatFeed(item(payload))).toMatchObject({ type: "PROBE ERROR", tone: "muted" });
    expect(text(payload)).toBe(want);
  });

  it("falls back to the name of a probe it does not know", () => {
    expect(text(attack("flood", "allowed", "200 OK"))).toBe("rogue → flood · 200");
  });

  it("keeps the raw result as the tooltip", () => {
    expect(formatFeed(item(attack("nats-dump", "error", "dial tcp: i/o timeout"))).title).toBe("dial tcp: i/o timeout");
  });
});

describe("steps", () => {
  it("shows the scenario's title, the step and its label", () => {
    expect(formatFeed(item(step(2, "Lock down")), [zeroTrust()])).toMatchObject({ type: "STEP", tone: "pending" });
    expect(text(step(2, "Lock down"), [zeroTrust()])).toBe("Zero-trust lock-down · 2 Lock down");
  });

  it("gives a revert no step number", () => {
    expect(text(step(0, "Reverted"), [zeroTrust()])).toBe("Zero-trust lock-down · Reverted");
  });

  it("uses the scenario's name until its title is known", () => {
    expect(text(step(1, "Attack (open)"))).toBe("zero-trust · 1 Attack (open)");
  });
});

describe("replays", () => {
  const replay = (replayed: number, total: number, durationMs: number) =>
    ({ kind: "replay", data: { replayed, total, durationMs, pod: "query-service-abc", at: AT } }) as const;

  it("shows how many events and how long", () => {
    expect(formatFeed(item(replay(18402, 18402, 23)))).toMatchObject({ type: "REPLAY", title: "query-service-abc" });
    expect(text(replay(18402, 18402, 23))).toBe("Replayed 18,402 events in 23 ms · pod abc");
    expect(text(replay(18402, 18402, 1900))).toBe("Replayed 18,402 events in 1.9 s · pod abc");
  });

  it("counts a single event as one", () => {
    expect(text(replay(1, 1, 23))).toBe("Replayed 1 event in 23 ms · pod abc");
  });

  it("does not pass a partial replay off as a full one", () => {
    expect(text(replay(18000, 18402, 23))).toBe("Replayed 18,000 of 18,402 events in 23 ms · pod abc");
  });
});

it("shows where the feed was cut, without a time of its own", () => {
  expect(formatFeed({ seq: 1, kind: "gap" })).toEqual({
    time: "",
    type: "FEED CUT",
    tone: "muted",
    detail: [{ text: "Connection lost, events may be missing here" }],
  });
});
