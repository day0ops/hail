import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, createApiFetch, type ApiFetch } from "../api/client";
import { endSession, getEvidence, getPreflight, listScenarios, resetDemo, ResetFailedError, stepScenario } from "./api";

const fetchMock = vi.fn<typeof fetch>();

let api: ApiFetch;

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  api = createApiFetch(() => Promise.resolve("tok-123"));
});

afterEach(() => {
  fetchMock.mockReset();
  vi.unstubAllGlobals();
});

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

describe("stepScenario", () => {
  it("posts to the scenario's step endpoint", async () => {
    fetchMock.mockResolvedValue(json({ name: "egress-control", title: "t", summary: "s", evidence: "e", currentStep: 1, steps: [], excludes: [], blockedBy: [] }));

    await stepScenario(api, "egress-control", "next");

    const [path, init] = fetchMock.mock.calls[0]!;
    expect(path).toBe("/api/ops/scenarios/egress-control/next");
    expect(init?.method).toBe("POST");
  });

  it("maps a 409 scenario_conflict body to ApiError.code and keeps blockedBy on body", async () => {
    fetchMock.mockResolvedValue(
      json({ error: { code: "scenario_conflict", message: "blocked" }, blockedBy: ["egress-control"] }, 409),
    );

    const err = await stepScenario(api, "mirror-rollout", "next").catch((e: unknown) => e);

    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 409, code: "scenario_conflict" });
    expect((err as ApiError).body).toMatchObject({ blockedBy: ["egress-control"] });
  });

  it("maps a 409 engine_busy body to ApiError.code", async () => {
    fetchMock.mockResolvedValue(json({ error: { code: "engine_busy", message: "busy" } }, 409));

    await expect(stepScenario(api, "egress-control", "revert")).rejects.toMatchObject({ status: 409, code: "engine_busy" });
  });
});

describe("listScenarios", () => {
  it("gets the scenario list", async () => {
    fetchMock.mockResolvedValue(json([]));
    await listScenarios(api);
    expect(fetchMock.mock.calls[0]![0]).toBe("/api/ops/scenarios");
  });
});

describe("getEvidence", () => {
  it("gets the evidence snapshot", async () => {
    fetchMock.mockResolvedValue(json({ counters: {}, tiles: {}, scenarios: {} }));
    await getEvidence(api);
    expect(fetchMock.mock.calls[0]![0]).toBe("/api/ops/evidence");
  });
});

describe("getPreflight", () => {
  it("gets the preflight report", async () => {
    fetchMock.mockResolvedValue(json({ ok: true, checks: [] }));
    await getPreflight(api);
    expect(fetchMock.mock.calls[0]![0]).toBe("/api/ops/preflight");
  });
});

describe("resetDemo", () => {
  it("posts to reset and resolves with the result", async () => {
    fetchMock.mockResolvedValue(json({ durationMs: 500, steps: [{ name: "purge-streams", durationMs: 10 }] }));

    await expect(resetDemo(api)).resolves.toEqual({ durationMs: 500, steps: [{ name: "purge-streams", durationMs: 10 }] });
    expect(fetchMock.mock.calls[0]![0]).toBe("/api/ops/reset");
    expect(fetchMock.mock.calls[0]![1]?.method).toBe("POST");
  });

  it("wraps a 500 reset_failed body in a ResetFailedError carrying the failure", async () => {
    const failure = {
      error: { code: "reset_failed", message: "reset: purge-streams: boom" },
      failedStep: "purge-streams",
      steps: [{ name: "stop-simulators", durationMs: 5 }],
    };
    fetchMock.mockResolvedValue(json(failure, 500));

    const err = await resetDemo(api).catch((e: unknown) => e);

    expect(err).toBeInstanceOf(ResetFailedError);
    expect((err as ResetFailedError).status).toBe(500);
    expect((err as ResetFailedError).failure).toEqual(failure);
  });
});

describe.each([
  ["resetDemo", resetDemo],
  ["endSession", endSession],
])("%s", (_, send) => {
  it("passes the abort signal on", async () => {
    fetchMock.mockResolvedValue(json({}));
    const { signal } = new AbortController();
    await send(api, signal);
    expect(fetchMock.mock.calls[0]![1]?.signal).toBe(signal);
  });
});

describe("endSession", () => {
  it("posts to end-session and resolves with the result", async () => {
    fetchMock.mockResolvedValue(json({ guestsDeleted: 3, reset: { durationMs: 10, steps: [] } }));

    await expect(endSession(api)).resolves.toEqual({ guestsDeleted: 3, reset: { durationMs: 10, steps: [] } });
    expect(fetchMock.mock.calls[0]![0]).toBe("/api/ops/end-session");
  });

  it("wraps a 500 reset_failed body, keeping guestsDeleted", async () => {
    const failure = {
      error: { code: "reset_failed", message: "end session: delete guests: boom" },
      failedStep: "delete-guests",
      steps: [],
      guestsDeleted: 2,
    };
    fetchMock.mockResolvedValue(json(failure, 500));

    const err = await endSession(api).catch((e: unknown) => e);

    expect(err).toBeInstanceOf(ResetFailedError);
    expect((err as ResetFailedError).failure).toEqual(failure);
  });
});
