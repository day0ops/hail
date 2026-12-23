import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryWrapper } from "../test/query";
import { json } from "../trips/fixtures";
import { useBrowserPreflight } from "./useBrowserPreflight";

const fetchMock = vi.fn<typeof fetch>();

const ORIGIN = "https://hail.example.com";
const T0 = Date.parse("2026-12-24T10:00:00.000Z");

const joinCode = () => Promise.resolve(json({ code: "J9SGRJ", joinUrl: `${ORIGIN}/join?code=J9SGRJ`, guests: 1, cap: 100 }));
const serverError = () => Promise.resolve(json({ error: { code: "internal", message: "x" } }, 500));
const hang = () => new Promise<Response>(() => {});

interface Mocks {
  /** Server `at`, in ms after the request was sent. */
  at?: number;
  /** How long the preflight request takes on the browser's clock. */
  took?: number;
  preflight?: () => Promise<Response>;
  join?: (signal?: AbortSignal) => Promise<Response>;
  origin?: (signal?: AbortSignal) => Promise<Response>;
}

function mockFetch({ at = 0, took = 0, preflight, join = joinCode, origin }: Mocks = {}) {
  fetchMock.mockImplementation((input, init) => {
    const path = String(input);
    const signal = init?.signal ?? undefined;
    if (path === "/api/ops/preflight") {
      if (preflight) return preflight();
      const sentAt = Date.now();
      vi.setSystemTime(sentAt + took);
      return Promise.resolve(json({ ok: true, checks: [], at: new Date(sentAt + at).toISOString() }));
    }
    if (path === "/api/join/code") return join(signal);
    if (path === ORIGIN) return origin ? origin(signal) : Promise.resolve(new Response(null));
    return Promise.resolve(json([]));
  });
}

const originCalls = () => fetchMock.mock.calls.filter(([p]) => String(p) === ORIGIN);

async function renderChecks() {
  const view = renderHook(() => useBrowserPreflight(), { wrapper: queryWrapper() });
  await act(() => vi.advanceTimersByTimeAsync(10));
  return view;
}

const check = (checks: ReturnType<typeof useBrowserPreflight>, name: string) => checks.find((c) => c.name === name);

beforeEach(() => {
  vi.useFakeTimers();
  vi.setSystemTime(T0);
  vi.stubGlobal("fetch", fetchMock);
});

afterEach(() => {
  fetchMock.mockReset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("browser-clock", () => {
  it.each([
    ["the server answered at once", { at: 0, took: 0 }],
    ["the preflight run was slow", { at: 8_000, took: 8_000 }],
    ["the server's clock reads the send time of a slow run", { at: 0, took: 8_000 }],
    ["at is 5 s before the request", { at: -5_000, took: 1_000 }],
    ["at is 5 s after the answer", { at: 6_000, took: 1_000 }],
  ])("passes when %s", async (_, mocks) => {
    mockFetch(mocks);
    const { result, unmount } = await renderChecks();

    expect(check(result.current, "browser-clock")).toMatchObject({ ok: true });
    unmount();
  });

  it.each([
    [{ at: 13_000, took: 1_000 }, "Browser clock is 12 s behind the server"],
    [{ at: -11_000, took: 1_000 }, "Browser clock is 12 s ahead of the server"],
    [{ at: 6_001, took: 1_000 }, "Browser clock is 5 s behind the server"],
    [{ at: -5_001, took: 0 }, "Browser clock is 5 s ahead of the server"],
  ])("fails for %o", async (mocks, detail) => {
    mockFetch(mocks);
    const { result, unmount } = await renderChecks();

    expect(check(result.current, "browser-clock")).toEqual({ name: "browser-clock", ok: false, detail });
    unmount();
  });

  it("is left out until the server report arrives", async () => {
    mockFetch({ preflight: hang });
    const { result, unmount } = await renderChecks();

    expect(check(result.current, "browser-clock")).toBeUndefined();
    unmount();
  });
});

describe("browser-public-url", () => {
  it("requests the join link's origin without CORS or cache, every 30 s with a 5 s timeout", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout");
    mockFetch();
    const { result, unmount } = await renderChecks();

    expect(originCalls()).toHaveLength(1);
    expect(originCalls()[0]?.[1]).toMatchObject({ mode: "no-cors", cache: "no-store", signal: expect.any(AbortSignal) });
    expect(timeout).toHaveBeenCalledWith(5_000);
    expect(check(result.current, "browser-public-url")).toMatchObject({ ok: true });

    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(originCalls()).toHaveLength(2);
    unmount();
  });

  it("is left out while the first request is in flight", async () => {
    mockFetch({ origin: hang });
    const { result, unmount } = await renderChecks();

    expect(check(result.current, "browser-public-url")).toBeUndefined();
    unmount();
  });

  it("fails on a network error, stays failed while retrying, and recovers", async () => {
    let answer: () => Promise<Response> = () => Promise.reject(new TypeError("Failed to fetch"));
    mockFetch({ origin: () => answer() });
    const { result, unmount } = await renderChecks();
    const failed = { name: "browser-public-url", ok: false, detail: `Can't reach ${ORIGIN} from this browser` };
    expect(check(result.current, "browser-public-url")).toEqual(failed);

    answer = hang;
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    expect(originCalls()).toHaveLength(2);
    expect(check(result.current, "browser-public-url")).toEqual(failed);

    answer = () => Promise.resolve(new Response(null));
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    unmount();
  });

  it("fails when the request times out", async () => {
    const timeout = new AbortController();
    vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => (ms === 5_000 ? timeout.signal : new AbortController().signal));
    mockFetch({
      origin: (signal) =>
        new Promise((_, reject) => signal?.addEventListener("abort", () => reject(new DOMException("timed out", "TimeoutError")))),
    });
    const { result, unmount } = await renderChecks();

    timeout.abort();
    await act(() => vi.advanceTimersByTimeAsync(10));

    expect(check(result.current, "browser-public-url")).toMatchObject({ ok: false });
    unmount();
  });

  it("fails, and stays failed across polls, when there is no join link to test", async () => {
    let answer = serverError;
    mockFetch({ join: () => answer() });
    const { result, unmount } = await renderChecks();
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    const failed = { name: "browser-public-url", ok: false, detail: "No join link to test: the join code didn't load" };
    expect(check(result.current, "browser-public-url")).toEqual(failed);

    answer = hang;
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    expect(check(result.current, "browser-public-url")).toEqual(failed);
    expect(originCalls()).toHaveLength(0);
    unmount();
  });
});
