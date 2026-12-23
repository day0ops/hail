import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useApi } from "../api/ApiScope";
import type { ApiFetch } from "../api/client";
import type { GuestTokens, JoinCode } from "../api/join";
import { OpsJoinPage } from "../ops/OpsJoinPage";
import { renderRoutes } from "../test/router";
import type { TripState } from "../ride/types";
import { json } from "../trips/fixtures";
import { AuthProvider, AuthSurface, useAuth } from "./AuthProvider";
import * as guestSession from "./guestSession";
import { navigateTo, reloadPage } from "./navigation";
import { RequireAuth } from "./RequireAuth";

const OPS_USER = {
  expired: false,
  access_token: "tok-ops",
  profile: { sub: "u-ops", preferred_username: "ops", tier: "standard", roles: ["ops"] },
};
let oidcUser: typeof OPS_USER | null;

const manager = {
  events: {
    addUserLoaded: vi.fn(),
    removeUserLoaded: vi.fn(),
    addUserUnloaded: vi.fn(),
    removeUserUnloaded: vi.fn(),
    addSilentRenewError: vi.fn(),
    removeSilentRenewError: vi.fn(),
    addAccessTokenExpired: vi.fn(),
    removeAccessTokenExpired: vi.fn(),
  },
  getUser: vi.fn(() => Promise.resolve(oidcUser)),
  signinRedirect: vi.fn(() => Promise.resolve()),
  signinCallback: vi.fn(() => Promise.resolve({ state: { returnTo: "/ops/join" } })),
  stopSilentRenew: vi.fn(),
  removeUser: vi.fn(() => Promise.resolve()),
};

vi.mock("./navigation", () => ({ navigateTo: vi.fn(), reloadPage: vi.fn() }));

vi.mock("../config", () => ({
  loadConfig: () => Promise.resolve({ publicURL: "http://x", authority: "http://x/auth", clientId: "hail-web" }),
}));

vi.mock("./oidc", async (importActual) => ({
  ...(await importActual<typeof import("./oidc")>()),
  createUserManager: () => manager,
}));

const fetchMock = vi.fn<typeof fetch>();

function tokens(n: number): GuestTokens {
  return {
    accessToken: `tok-${n}`,
    refreshToken: `ref-${n}`,
    expiresIn: 300,
    refreshExpiresIn: 14_400,
    guest: { id: "g1", name: "Guest 7F3A", tier: "beta" },
  };
}

const requests = () => fetchMock.mock.calls.map(([p]) => String(p));
const bearer = (call: Parameters<typeof fetch> | undefined) => new Headers(call?.[1]?.headers).get("Authorization");

function Who() {
  const { mode, user } = useAuth();
  return (
    <p>
      {mode}:{user?.name}
    </p>
  );
}

const probe: { logout?: () => Promise<void>; api?: ApiFetch } = {};
function Probe() {
  const { logout } = useAuth();
  const api = useApi();
  useEffect(() => {
    probe.logout = logout;
    probe.api = api;
  }, [logout, api]);
  return null;
}

function renderApp(initial: string, page: ReactNode, opts: { oidcOnly?: boolean } = {}) {
  return renderRoutes(initial, [
    {
      path: initial.split("?")[0]!,
      component: () => (
        <AuthProvider>
          <AuthSurface oidcOnly={opts.oidcOnly ?? false}>
            <Probe />
            <RequireAuth>{page}</RequireAuth>
          </AuthSurface>
        </AuthProvider>
      ),
    },
    { path: "/join", component: () => <p>Join page</p> },
  ]);
}

/** Writes the stored guest the way another tab would: storage changes, then a storage event. */
function otherTabWrites(record: object | null) {
  if (record) localStorage.setItem(guestSession.STORAGE_KEY, JSON.stringify(record));
  else localStorage.removeItem(guestSession.STORAGE_KEY);
  window.dispatchEvent(new StorageEvent("storage", { key: guestSession.STORAGE_KEY }));
}

const otherTabGuest = (id: string, n: number) => ({
  ended: false,
  code: "J9SGRJ",
  guest: { id, name: "Guest 9C2D", tier: "standard" },
  accessToken: `tok-${n}`,
  refreshToken: `ref-${n}`,
  expiresAt: Date.now() + 300_000,
});

function guestJoinsInAnotherTab() {
  otherTabWrites(otherTabGuest("g9", 9));
}

beforeEach(() => {
  oidcUser = null;
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
  manager.signinRedirect.mockClear();
  manager.removeUser.mockClear();
  manager.getUser.mockImplementation(() => Promise.resolve(oidcUser));
  vi.mocked(navigateTo).mockClear();
  vi.mocked(reloadPage).mockClear();
  vi.spyOn(console, "warn").mockImplementation(() => {});
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("AuthProvider guest mode", () => {
  it("signs in a stored guest without Keycloak and calls the API with the guest token", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockResolvedValue(json({ ok: true }));
    renderApp("/ride", <Who />);

    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();
    await probe.api!("/api/anything");

    expect(new Headers(fetchMock.mock.calls[0]![1]!.headers).get("Authorization")).toBe("Bearer tok-1");
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });

  it("shows the ended screen once refresh says the session ended, and Join again uses the last code", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(Date.now() + 300_000);
    fetchMock.mockResolvedValue(json({ error: { code: "session_ended", message: "ended" } }, 401));
    const router = renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    await act(() => expect(probe.api!("/api/anything")).rejects.toThrow());

    expect(screen.getByRole("heading", { name: "Your guest session has ended" })).toBeInTheDocument();
    expect(screen.queryByText(/guest:/)).not.toBeInTheDocument();
    expect(manager.signinRedirect).not.toHaveBeenCalled();

    await userEvent.click(screen.getByRole("link", { name: "Join again" }));

    expect(await screen.findByText("Join page")).toBeInTheDocument();
    expect(router.state.location.search).toEqual({ code: "J9SGRJ" });
  });

  it("sends a guest to Keycloak inside an OIDC-only surface", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    window.history.pushState({}, "", "/ops/join");
    // RequireAuth redirects from a passive effect, which React flushes in its
    // own task after the splash is in the DOM, so wait for the call itself.
    const redirected = new Promise<unknown>((resolve) =>
      manager.signinRedirect.mockImplementationOnce((...args: unknown[]) => {
        resolve(args[0]);
        return Promise.resolve();
      }),
    );
    renderApp("/ops/join", <Who />, { oidcOnly: true });

    expect(await screen.findByText("Taking you to sign in")).toBeInTheDocument();
    expect(await redirected).toEqual({ state: { returnTo: "/ops/join" } });
  });

  it("keeps /ops/join on the Keycloak user and token when a guest joins in another tab", async () => {
    oidcUser = OPS_USER;
    const code = (c: string): JoinCode => ({ code: c, joinUrl: `https://hail.example.com/join?code=${c}`, guests: 1, cap: 100 });
    fetchMock.mockImplementation((input) =>
      Promise.resolve(json(String(input) === "/api/join/code/rotate" ? code("K7PQ2M") : code("J9SGRJ"))),
    );
    renderApp("/ops/join", <OpsJoinPage />, { oidcOnly: true });
    expect(await screen.findByText("J9SGRJ")).toBeInTheDocument();

    act(() => guestJoinsInAnotherTab());
    await userEvent.click(screen.getByRole("button", { name: "Rotate code" }));

    expect(await screen.findByText("K7PQ2M")).toBeInTheDocument();
    expect(screen.queryByText("Presenter access only")).not.toBeInTheDocument();
    const calls = fetchMock.mock.calls.filter(([p]) => String(p).startsWith("/api/join/code"));
    expect(calls.map(([p]) => String(p))).toEqual(["/api/join/code", "/api/join/code/rotate"]);
    expect(calls.map(bearer)).toEqual(["Bearer tok-ops", "Bearer tok-ops"]);
    expect(manager.removeUser).not.toHaveBeenCalled();
    expect(guestSession.load()).toMatchObject({ ended: false, accessToken: "tok-9" });
  });

  it("never remounts its subtree when a navigation toggles the surface", async () => {
    oidcUser = OPS_USER;
    guestSession.save(tokens(1), "J9SGRJ");
    const mounted = vi.fn();
    function Counter() {
      useEffect(() => mounted(), []);
      return <Who />;
    }
    const app = (oidcOnly: boolean) => (
      <AuthProvider>
        <AuthSurface oidcOnly={oidcOnly}>
          <Counter />
        </AuthSurface>
      </AuthProvider>
    );
    const view = render(app(false));
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    view.rerender(app(true));

    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();
    expect(mounted).toHaveBeenCalledOnce();
  });

  it("keeps the Keycloak user when a guest joins, and falls back to it on Leave", async () => {
    oidcUser = OPS_USER;
    vi.spyOn(console, "error").mockImplementation(() => {});
    renderApp("/ride", <Who />);
    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();

    act(() => guestSession.save(tokens(1), "J9SGRJ"));
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();
    expect(manager.removeUser).not.toHaveBeenCalled();

    await act(() => probe.logout!());

    expect(screen.getByText("oidc:ops")).toBeInTheDocument();
    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/ride");
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });

  it("sends a guest without a Keycloak session back to /join on Leave", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    await act(() => probe.logout!());

    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });

  it("frees the guest slot on Leave", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    await act(() => probe.logout!());

    await vi.waitFor(() => {
      const calls = fetchMock.mock.calls.filter(([p]) => String(p) === "/api/join/me");
      expect(calls).toHaveLength(1);
      expect(calls[0]![1]).toMatchObject({ method: "DELETE" });
      expect(bearer(calls[0])).toBe("Bearer tok-1");
    });
    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
  });

  /** Renders a guest whose current ride is in state, answering its cancel with `cancel`. */
  async function renderGuestWithRide(state: TripState | null, cancel = () => Promise.resolve(json({ id: "t1", state: "Cancelled" }))) {
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockImplementation((input) => {
      const path = String(input);
      if (path === "/api/query/me/trip") return Promise.resolve(json({ trip: state && { id: "t1", state } }));
      return path.endsWith("/cancel") ? cancel() : Promise.resolve(new Response(null, { status: 204 }));
    });
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();
  }

  it.each<TripState>(["Requested", "DriverAssigned", "DriverArrived"])("cancels a ride in %s before it frees the guest slot on Leave", async (state) => {
    await renderGuestWithRide(state);

    await act(() => probe.logout!());

    expect(requests()).toEqual(["/api/query/me/trip", "/api/trips/rides/t1/cancel", "/api/join/me"]);
    const cancel = fetchMock.mock.calls[1]!;
    expect(cancel[1]).toMatchObject({ method: "POST", keepalive: true });
    expect(bearer(cancel)).toBe("Bearer tok-1");
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
  });

  it.each<TripState | null>(["InProgress", "Completed", null])("has nothing to cancel on Leave when the ride is %s", async (state) => {
    await renderGuestWithRide(state);

    await act(() => probe.logout!());

    expect(requests()).toEqual(["/api/query/me/trip", "/api/join/me"]);
  });

  it("leaves when the ride cannot be cancelled", async () => {
    await renderGuestWithRide("Requested", () => Promise.resolve(new Response(null, { status: 503 })));

    await act(() => probe.logout!());

    expect(requests().at(-1)).toBe("/api/join/me");
    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    expect(console.warn).toHaveBeenCalled();
  });

  it("leaves within a second when the cancel never answers", async () => {
    await renderGuestWithRide("Requested", () => new Promise(() => {}));
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });

    const leaving = probe.logout!();
    await act(() => vi.advanceTimersByTimeAsync(1_000));
    await act(() => leaving);

    expect(requests().at(-1)).toBe("/api/join/me");
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
  });

  /** Renders a guest whose access token has expired, answering the token refresh with `refresh`. */
  async function renderExpiredGuest(refresh: () => Promise<Response>) {
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockImplementation((input) =>
      String(input) === "/api/join/refresh" ? refresh() : Promise.resolve(new Response(null, { status: 204 })),
    );
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(Date.now() + 300_000);
  }
  it("refreshes an expired token before it frees the guest slot on Leave", async () => {
    await renderExpiredGuest(() => Promise.resolve(json(tokens(2))));

    await act(() => probe.logout!());

    expect(requests()).toEqual(["/api/join/refresh", "/api/query/me/trip", "/api/join/me"]);
    const del = fetchMock.mock.calls[2]!;
    // keepalive lets the request outlive the page that Leave navigates away from.
    expect(del[1]).toMatchObject({ method: "DELETE", keepalive: true });
    expect(bearer(del)).toBe("Bearer tok-2");
    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
  });

  it("leaves anyway when the token refresh fails", async () => {
    await renderExpiredGuest(() => Promise.resolve(new Response(null, { status: 503 })));

    await act(() => probe.logout!());

    expect(requests()).toEqual(["/api/join/refresh"]);
    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    expect(console.warn).toHaveBeenCalled();
  });

  it("leaves after a short wait when the token refresh never answers", async () => {
    let answer!: () => void;
    await renderExpiredGuest(() => new Promise((r) => (answer = () => r(json(tokens(2))))));

    const leaving = probe.logout!();
    await act(() => vi.advanceTimersByTimeAsync(2_900));
    expect(navigateTo).not.toHaveBeenCalled();
    await act(() => vi.advanceTimersByTimeAsync(100));
    await act(() => leaving);

    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    // A late answer must not bring the session back.
    answer();
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(guestSession.load()).toBeNull();
  });

  it("still clears the session and navigates away when freeing the guest slot fails", async () => {
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockResolvedValue(new Response(null, { status: 500 }));
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    await act(() => probe.logout!());

    expect(guestSession.load()).toBeNull();
    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    await vi.waitFor(() => expect(console.warn).toHaveBeenCalled());
  });

  it("treats an expired stored Keycloak session as signed out on Leave", async () => {
    oidcUser = { ...OPS_USER, expired: true };
    guestSession.save(tokens(1), "J9SGRJ");
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    await act(() => probe.logout!());

    expect(navigateTo).toHaveBeenCalledWith("/join?code=J9SGRJ");
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });

  it("waits for the stored Keycloak session to load before Leave picks where to go", async () => {
    oidcUser = OPS_USER;
    guestSession.save(tokens(1), "J9SGRJ");
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    manager.getUser.mockImplementation(async () => {
      await gate;
      return oidcUser;
    });
    renderApp("/ride", <Who />);
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();

    const leaving = probe.logout!();
    await act(() => Promise.resolve());
    expect(navigateTo).not.toHaveBeenCalled();
    release();
    await act(() => leaving);

    expect(navigateTo).toHaveBeenCalledWith("/ride");
  });

  it("reloads a rider page when another tab changes who the rider is", async () => {
    oidcUser = OPS_USER;
    renderApp("/ride", <Who />);
    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();

    act(() => otherTabWrites(otherTabGuest("g9", 9)));
    expect(reloadPage).toHaveBeenCalledTimes(1);

    // The same guest refreshing its tokens, or its session ending, is not a new identity.
    act(() => otherTabWrites(otherTabGuest("g9", 10)));
    act(() => otherTabWrites({ ended: true, code: "J9SGRJ" }));
    expect(reloadPage).toHaveBeenCalledTimes(1);

    act(() => otherTabWrites(otherTabGuest("g10", 11)));
    act(() => otherTabWrites(null));
    expect(reloadPage).toHaveBeenCalledTimes(3);
  });

  it("does not reload for changes made in this tab", async () => {
    oidcUser = OPS_USER;
    renderApp("/ride", <Who />);
    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();
    act(() => guestSession.save(tokens(1), "J9SGRJ"));
    act(() => guestSession.clear());
    expect(reloadPage).not.toHaveBeenCalled();
  });

  it("does not reload an OIDC-only page when a guest joins in another tab", async () => {
    oidcUser = OPS_USER;
    renderApp("/ops/join", <Who />, { oidcOnly: true });
    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();

    act(() => guestJoinsInAnotherTab());

    expect(reloadPage).not.toHaveBeenCalled();
    expect(screen.getByText("oidc:ops")).toBeInTheDocument();
  });

  it("retries a rider request's 401 with the rider token even after the page switched to the OIDC-only surface", async () => {
    oidcUser = OPS_USER;
    guestSession.save(tokens(1), "J9SGRJ");
    let reject401!: () => void;
    let calls = 0;
    fetchMock.mockImplementation((input) => {
      const path = String(input);
      if (path === "/api/join/refresh") return Promise.resolve(json(tokens(2)));
      calls += 1;
      if (calls === 1) return new Promise((r) => (reject401 = () => r(new Response("", { status: 401 }))));
      return Promise.resolve(json({ ok: true }));
    });
    const app = (oidcOnly: boolean) => (
      <AuthProvider>
        <AuthSurface oidcOnly={oidcOnly}>
          <Probe />
          <Who />
        </AuthSurface>
      </AuthProvider>
    );
    const view = render(app(false));
    expect(await screen.findByText("guest:Guest 7F3A")).toBeInTheDocument();
    const riderApi = probe.api!;

    const pending = riderApi("/api/trips/rides");
    await vi.waitFor(() => expect(calls).toBe(1));
    view.rerender(app(true));
    expect(await screen.findByText("oidc:ops")).toBeInTheDocument();
    reject401();
    await act(() => pending);

    const tripCalls = fetchMock.mock.calls.filter(([p]) => String(p) === "/api/trips/rides");
    expect(tripCalls.map(bearer)).toEqual(["Bearer tok-1", "Bearer tok-2"]);
  });
});
