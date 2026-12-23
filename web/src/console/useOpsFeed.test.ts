import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useOpsFeed } from "./useOpsFeed";

const accessToken = vi.fn<(opts?: { refresh?: boolean }) => Promise<string>>();
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ accessToken }) }));

const fetchMock = vi.fn<typeof fetch>();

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

describe("useOpsFeed", () => {
  it("has no snapshot to wait for, so it shows events as soon as they arrive", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFeed());
    await flush();

    s.send("domain", { type: "RideRequested", tripId: "t1", guest: false, at: "2026-01-01T00:00:00Z" });
    await flush();
    expect(result.current).toHaveLength(1);
    expect(result.current[0]).toEqual({
      kind: "domain",
      at: "2026-01-01T00:00:00Z",
      data: { type: "RideRequested", tripId: "t1", guest: false, at: "2026-01-01T00:00:00Z" },
    });
    unmount();
  });

  it("keeps newest first", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFeed());
    await flush();

    s.send("step", { scenario: "a", step: 1, label: "one", at: "2026-01-01T00:00:00Z" });
    s.send("step", { scenario: "a", step: 2, label: "two", at: "2026-01-01T00:00:01Z" });
    await flush();
    expect(result.current.map((i) => (i.data as { label: string }).label)).toEqual(["two", "one"]);
    unmount();
  });

  it("caps at the given limit, dropping the oldest", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFeed(2));
    await flush();

    s.send("probe", { probe: "p1", outcome: "denied", detail: "", at: "2026-01-01T00:00:00Z" });
    s.send("probe", { probe: "p2", outcome: "denied", detail: "", at: "2026-01-01T00:00:01Z" });
    s.send("probe", { probe: "p3", outcome: "denied", detail: "", at: "2026-01-01T00:00:02Z" });
    await flush();
    expect(result.current).toHaveLength(2);
    expect(result.current.map((i) => (i.data as { probe: string }).probe)).toEqual(["p3", "p2"]);
    unmount();
  });

  it("never appends anything for a heartbeat-only chunk", async () => {
    const s = sseResponse();
    fetchMock.mockResolvedValueOnce(s.res);
    const { result, unmount } = renderHook(() => useOpsFeed());
    await flush();

    s.sendRaw(": hb\n\n");
    await flush();
    expect(result.current).toHaveLength(0);
    unmount();
  });
});
