import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { GuestTokens } from "../api/join";
import { json } from "../trips/fixtures";
import * as guestSession from "./guestSession";
import { GuestSessionEndedError } from "./guestSession";

const fetchMock = vi.fn<typeof fetch>();

function tokens(n: number, expiresIn = 300): GuestTokens {
  return {
    accessToken: `tok-${n}`,
    refreshToken: `ref-${n}`,
    expiresIn,
    refreshExpiresIn: 14_400,
    guest: { id: "g1", name: "Guest 7F3A", tier: "beta" },
  };
}

const refreshCalls = () => fetchMock.mock.calls.filter(([p]) => String(p) === "/api/join/refresh");

function serveRefreshes(...responses: (() => Response)[]) {
  for (const r of responses) fetchMock.mockImplementationOnce(() => Promise.resolve(r()));
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-15T10:00:00Z"));
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("guestSession", () => {
  it("stores the session under hail.guest and loads it back", () => {
    guestSession.save(tokens(1), "J9SGRJ");

    expect(localStorage.getItem("hail.guest")).toContain("tok-1");
    expect(guestSession.load()).toMatchObject({ ended: false, code: "J9SGRJ", guest: { name: "Guest 7F3A" } });

    guestSession.clear();
    expect(localStorage.getItem("hail.guest")).toBeNull();
    expect(guestSession.load()).toBeNull();
  });

  it("ignores a malformed stored value", () => {
    localStorage.setItem("hail.guest", "{not json");
    expect(guestSession.load()).toBeNull();
    localStorage.setItem("hail.guest", JSON.stringify({ ended: false, code: "X" }));
    expect(guestSession.load()).toBeNull();
  });

  it("returns the stored token while it is fresh", async () => {
    guestSession.save(tokens(1), "J9SGRJ");

    await expect(guestSession.accessToken()).resolves.toBe("tok-1");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("shares one refresh across concurrent callers once the token expires", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    vi.setSystemTime(Date.now() + 300_000);
    let release!: () => void;
    fetchMock.mockImplementationOnce(() => new Promise((r) => (release = () => r(json(tokens(2))))));

    const calls = [
      ...Array.from({ length: 4 }, () => guestSession.accessToken()),
      guestSession.accessToken({ refresh: true }),
    ];
    release();

    await expect(Promise.all(calls)).resolves.toEqual(Array(5).fill("tok-2"));
    expect(refreshCalls()).toHaveLength(1);
    expect(JSON.parse(String(refreshCalls()[0]![1]!.body))).toEqual({ refreshToken: "ref-1" });
    expect(guestSession.load()).toMatchObject({ accessToken: "tok-2", refreshToken: "ref-2", code: "J9SGRJ" });
  });

  it("refreshes at most once per access token, so a rejected token cannot loop", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    serveRefreshes(() => json(tokens(2)), () => json(tokens(3)));

    // A server rejection forces one refresh; repeating it on the new token is a no-op.
    await expect(guestSession.accessToken({ refresh: true })).resolves.toBe("tok-2");
    await expect(guestSession.accessToken({ refresh: true })).resolves.toBe("tok-2");
    await expect(guestSession.accessToken({ refresh: true })).resolves.toBe("tok-2");
    expect(refreshCalls()).toHaveLength(1);

    // The next expiry refreshes again, and so would one more rejection after it.
    vi.setSystemTime(Date.now() + 300_000);
    await expect(guestSession.accessToken()).resolves.toBe("tok-3");
    await expect(guestSession.accessToken()).resolves.toBe("tok-3");
    expect(refreshCalls()).toHaveLength(2);
  });

  it("revalidates without spending the token's forced refresh", async () => {
    // Token numbers unique to this test: the forced-refresh guard is module state.
    guestSession.save(tokens(21), "J9SGRJ");
    serveRefreshes(() => json(tokens(22)), () => json(tokens(23)));

    await guestSession.revalidate();
    expect(guestSession.load()).toMatchObject({ accessToken: "tok-22" });

    // A server rejection of the revalidated token still gets its one forced refresh.
    await expect(guestSession.accessToken({ refresh: true })).resolves.toBe("tok-23");
    expect(refreshCalls()).toHaveLength(2);
  });

  it("revalidate reports an ended session", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    serveRefreshes(() => json({ error: { code: "session_ended", message: "ended" } }, 401));

    await expect(guestSession.revalidate()).rejects.toBeInstanceOf(GuestSessionEndedError);
    expect(guestSession.load()).toEqual({ ended: true, code: "J9SGRJ" });
  });

  it("ends the session when the refresh says session_ended", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    vi.setSystemTime(Date.now() + 300_000);
    const listener = vi.fn();
    const unsubscribe = guestSession.subscribe(listener);
    serveRefreshes(() => json({ error: { code: "session_ended", message: "your guest session has ended" } }, 401));

    await expect(guestSession.accessToken()).rejects.toBeInstanceOf(GuestSessionEndedError);

    expect(guestSession.load()).toEqual({ ended: true, code: "J9SGRJ" });
    expect(localStorage.getItem("hail.guest")).not.toMatch(/tok-|ref-/);
    expect(listener).toHaveBeenCalled();
    // An ended session never calls refresh again.
    await expect(guestSession.accessToken({ refresh: true })).rejects.toBeInstanceOf(GuestSessionEndedError);
    expect(refreshCalls()).toHaveLength(1);
    unsubscribe();
  });

  it("keeps the session on a transient refresh failure", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    vi.setSystemTime(Date.now() + 300_000);
    serveRefreshes(() => json({ error: { code: "internal", message: "internal error" } }, 500), () => json(tokens(2)));

    await expect(guestSession.accessToken()).rejects.not.toBeInstanceOf(GuestSessionEndedError);
    expect(guestSession.load()).toMatchObject({ ended: false, accessToken: "tok-1" });

    await expect(guestSession.accessToken()).resolves.toBe("tok-2");
  });

  it("does not bring back a session cleared while its refresh was in flight", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    vi.setSystemTime(Date.now() + 300_000);
    let release!: () => void;
    fetchMock.mockImplementationOnce(() => new Promise((r) => (release = () => r(json(tokens(2))))));

    const pending = guestSession.accessToken();
    guestSession.clear();
    release();

    await expect(pending).rejects.toThrow();
    expect(guestSession.load()).toBeNull();
  });

  it("notifies subscribers of saves and clears", () => {
    const listener = vi.fn();
    const unsubscribe = guestSession.subscribe(listener);

    guestSession.save(tokens(1), "J9SGRJ");
    guestSession.clear();
    unsubscribe();
    guestSession.save(tokens(2), "J9SGRJ");

    expect(listener).toHaveBeenCalledTimes(2);
  });
});
