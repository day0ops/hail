import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryWrapper } from "../test/query";
import { json } from "../trips/fixtures";
import { useConsoleQueries } from "./useConsoleQueries";

const fetchMock = vi.fn<typeof fetch>();

const BODIES: Record<string, unknown> = {
  "/api/ops/scenarios": [{ name: "replay" }],
  "/api/ops/evidence": { counters: { activeTrips: 8 } },
  "/api/ops/preflight": { ok: true, checks: [] },
  "/api/join/code": { code: "J9SGRJ" },
};

const callsTo = (path: string) => fetchMock.mock.calls.filter(([p]) => String(p) === path).length;

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockImplementation((input) => Promise.resolve(json(BODIES[String(input)])));
});

afterEach(() => {
  fetchMock.mockReset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("useConsoleQueries", () => {
  it("reads every console endpoint with the caller's token", async () => {
    const { result, unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));

    expect(result.current.scenarios.data).toEqual(BODIES["/api/ops/scenarios"]);
    expect(result.current.evidence.data).toEqual(BODIES["/api/ops/evidence"]);
    expect(result.current.preflight.data).toEqual({ ...(BODIES["/api/ops/preflight"] as object), sentAt: expect.any(Number), answeredAt: expect.any(Number) });
    expect(result.current.joinCode.data).toEqual(BODIES["/api/join/code"]);
    for (const [, init] of fetchMock.mock.calls) expect(new Headers(init?.headers).get("Authorization")).toBe("Bearer tok");
    unmount();
  });

  it.each([
    ["preflight", "/api/ops/preflight"],
    ["evidence", "/api/ops/evidence"],
  ] as const)("fails a %s poll that never answers, so an old result does not stand as current", async (query, path) => {
    const timeout = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockReturnValue(timeout.signal);
    const { result, unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));
    expect(result.current[query].isSuccess).toBe(true);

    fetchMock.mockImplementation(
      (input, init) =>
        new Promise((resolve, reject) => {
          if (String(input) !== path) resolve(json(BODIES[String(input)]));
          else init?.signal?.addEventListener("abort", () => reject(new DOMException("timed out", "TimeoutError")));
        }),
    );
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    timeout.abort();
    await act(() => vi.advanceTimersByTimeAsync(10));

    expect(result.current[query].isError).toBe(true);
    unmount();
  });

  it("times the preflight request on the browser's clock", async () => {
    vi.setSystemTime(1_000);
    fetchMock.mockImplementation((input) => {
      if (String(input) === "/api/ops/preflight") vi.setSystemTime(Date.now() + 2_000);
      return Promise.resolve(json(BODIES[String(input)]));
    });
    const { result, unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));

    const { sentAt, answeredAt } = result.current.preflight.data!;
    expect(answeredAt - sentAt).toBeGreaterThanOrEqual(2_000);
    expect(sentAt).toBeLessThan(1_100);
    unmount();
  });

  it("fails a join code request that never answers", async () => {
    const timeout = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockReturnValue(timeout.signal);
    fetchMock.mockImplementation(
      (input, init) =>
        new Promise((resolve, reject) => {
          if (String(input) !== "/api/join/code") resolve(json(BODIES[String(input)]));
          else init?.signal?.addEventListener("abort", () => reject(new DOMException("timed out", "TimeoutError")));
        }),
    );
    const { result, unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));
    timeout.abort();
    await act(() => vi.advanceTimersByTimeAsync(10));

    expect(result.current.joinCode.isError).toBe(true);
    unmount();
  });

  it("polls each endpoint at its own cadence", async () => {
    const { unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));
    const paths = ["/api/ops/evidence", "/api/ops/scenarios", "/api/join/code", "/api/ops/preflight"];
    expect(paths.map(callsTo)).toEqual([1, 1, 1, 1]);

    // Every 1, 2, 5 and 30 s; half a period short of the next poll allows for the time each fetch takes.
    await act(() => vi.advanceTimersByTimeAsync(10_500));
    expect(paths.map(callsTo)).toEqual([11, 6, 3, 1]);
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(callsTo("/api/ops/preflight")).toBe(2);
    unmount();
  });

  it("checks a failing preflight again every 5 s until it passes", async () => {
    let ok = false;
    fetchMock.mockImplementation((input) => Promise.resolve(json(String(input) === "/api/ops/preflight" ? { ok, checks: [] } : BODIES[String(input)])));
    const { unmount } = renderHook(() => useConsoleQueries(), { wrapper: queryWrapper() });
    await act(() => vi.advanceTimersByTimeAsync(10));
    ok = true;
    await act(() => vi.advanceTimersByTimeAsync(5_500));
    expect(callsTo("/api/ops/preflight")).toBe(2);
    await act(() => vi.advanceTimersByTimeAsync(20_000));
    expect(callsTo("/api/ops/preflight")).toBe(2);
    unmount();
  });
});
