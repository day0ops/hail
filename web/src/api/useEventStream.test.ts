import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { backoffMs, UNAVAILABLE_AFTER, useEventStream } from "./useEventStream";

const accessToken = vi.fn<(opts?: { refresh?: boolean }) => Promise<string>>();
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ accessToken }) }));

const fetchMock = vi.fn<typeof fetch>();

/** A 200 SSE response whose body the test writes to. */
function sseResponse() {
  let ctrl!: ReadableStreamDefaultController<Uint8Array>;
  const body = new ReadableStream<Uint8Array>({ start: (c) => void (ctrl = c) });
  const enc = new TextEncoder();
  return {
    res: new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
    send: (event: string, data: unknown) => ctrl.enqueue(enc.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)),
    sendRaw: (chunk: string) => ctrl.enqueue(enc.encode(chunk)),
    close: () => ctrl.close(),
  };
}

const flush = () => act(() => vi.advanceTimersByTimeAsync(0));

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal("fetch", fetchMock);
  vi.spyOn(console, "warn").mockImplementation(() => {});
  let n = 0;
  accessToken.mockImplementation(() => Promise.resolve(`tok-${++n}`));
});

afterEach(() => {
  fetchMock.mockReset();
  accessToken.mockReset();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const authHeader = (call: number) => new Headers(fetchMock.mock.calls[call]![1]?.headers).get("Authorization");

describe("useEventStream", () => {
  it("reconnects with capped backoff after a dropped body", async () => {
    const first = sseResponse();
    const second = sseResponse();
    fetchMock.mockResolvedValueOnce(first.res).mockResolvedValueOnce(second.res);
    const onEvent = vi.fn();
    const { result, unmount } = renderHook(() => useEventStream("/api/ops/feed", onEvent, { requiresSnapshot: false }));
    await flush();
    expect(result.current).toBe("live");

    first.close();
    await flush();
    expect(result.current).toBe("reconnecting");

    await act(() => vi.advanceTimersByTimeAsync(backoffMs(0)));
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(authHeader(1)).toBe("Bearer tok-2");
    unmount();
  });

  it("refreshes the token once on a 401, then backs off on a repeat", async () => {
    const ok = sseResponse();
    fetchMock.mockResolvedValueOnce(new Response("", { status: 401 })).mockResolvedValueOnce(ok.res);
    const onEvent = vi.fn();
    const { result, unmount } = renderHook(() => useEventStream("/api/query/ops/stream", onEvent));
    await flush();

    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(accessToken).toHaveBeenNthCalledWith(1, undefined);
    expect(accessToken).toHaveBeenNthCalledWith(2, { refresh: true });
    expect(authHeader(1)).toBe("Bearer tok-2");

    ok.send("snapshot", { ok: true });
    await flush();
    expect(result.current).toBe("live");
    unmount();
  });

  it("reports unavailable after repeated failed first connects, and keeps retrying", async () => {
    const s = sseResponse();
    fetchMock
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce(s.res);
    const onEvent = vi.fn();
    const { result, unmount } = renderHook(() => useEventStream("/api/query/ops/stream", onEvent));
    await flush();
    expect(result.current).toBe("reconnecting");

    for (let i = 0; i < UNAVAILABLE_AFTER - 1; i++) {
      await act(() => vi.advanceTimersByTimeAsync(backoffMs(i)));
    }
    expect(result.current).toBe("unavailable");

    await act(() => vi.advanceTimersByTimeAsync(backoffMs(UNAVAILABLE_AFTER - 1)));
    expect(fetchMock).toHaveBeenCalledTimes(UNAVAILABLE_AFTER + 1);
    s.send("snapshot", { ok: true });
    await flush();
    expect(result.current).toBe("live");
    unmount();
  });

  describe("snapshot gating (requiresSnapshot: true, the default)", () => {
    it("stays connecting and drops events until a literal snapshot event arrives", async () => {
      const s = sseResponse();
      fetchMock.mockResolvedValueOnce(s.res);
      const onEvent = vi.fn();
      const { result, unmount } = renderHook(() => useEventStream("/api/query/me/stream", onEvent));
      await flush();

      s.send("trip", { id: "t1" });
      await flush();
      expect(onEvent).not.toHaveBeenCalled();
      expect(result.current).toBe("connecting");

      s.send("snapshot", { ok: true });
      await flush();
      expect(result.current).toBe("live");
      expect(onEvent).toHaveBeenCalledTimes(1);
      expect(onEvent).toHaveBeenCalledWith({ event: "snapshot", data: JSON.stringify({ ok: true }) });
      unmount();
    });
  });

  describe("requiresSnapshot: false", () => {
    it("is live as soon as it connects and dispatches every event, with no snapshot ever sent", async () => {
      const s = sseResponse();
      fetchMock.mockResolvedValueOnce(s.res);
      const onEvent = vi.fn();
      const { result, unmount } = renderHook(() => useEventStream("/api/ops/feed", onEvent, { requiresSnapshot: false }));
      await flush();
      expect(result.current).toBe("live");

      s.send("domain", { type: "RideRequested", at: "2026-01-01T00:00:00Z" });
      await flush();
      expect(onEvent).toHaveBeenCalledTimes(1);
      unmount();
    });

    it("never dispatches for a heartbeat-only chunk", async () => {
      const s = sseResponse();
      fetchMock.mockResolvedValueOnce(s.res);
      const onEvent = vi.fn();
      const { unmount } = renderHook(() => useEventStream("/api/ops/feed", onEvent, { requiresSnapshot: false }));
      await flush();

      s.sendRaw(": hb\n\n");
      await flush();
      expect(onEvent).not.toHaveBeenCalled();
      unmount();
    });
  });
});

describe("backoffMs", () => {
  it("caps at 8 s", () => {
    expect([0, 1, 2, 3, 4, 10].map(backoffMs)).toEqual([1000, 2000, 4000, 8000, 8000, 8000]);
  });
});
