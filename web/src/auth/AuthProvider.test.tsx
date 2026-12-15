import { useEffect } from "react";
import { act, render, screen } from "@testing-library/react";
import { ErrorResponse } from "oidc-client-ts";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AuthProvider, useAuth } from "./AuthProvider";
import { RequireAuth } from "./RequireAuth";

type Listener = (arg?: unknown) => unknown;

class FakeEvents {
  private listeners = new Map<string, Set<Listener>>();
  private add(name: string, fn: Listener) {
    if (!this.listeners.has(name)) this.listeners.set(name, new Set());
    this.listeners.get(name)!.add(fn);
  }
  private remove(name: string, fn: Listener) {
    this.listeners.get(name)?.delete(fn);
  }
  addUserLoaded = (fn: Listener) => this.add("loaded", fn);
  removeUserLoaded = (fn: Listener) => this.remove("loaded", fn);
  addUserUnloaded = (fn: Listener) => this.add("unloaded", fn);
  removeUserUnloaded = (fn: Listener) => this.remove("unloaded", fn);
  addSilentRenewError = (fn: Listener) => this.add("renewError", fn);
  removeSilentRenewError = (fn: Listener) => this.remove("renewError", fn);
  addAccessTokenExpired = (fn: Listener) => this.add("expired", fn);
  removeAccessTokenExpired = (fn: Listener) => this.remove("expired", fn);
  count() {
    return [...this.listeners.values()].reduce((n, s) => n + s.size, 0);
  }
  emit(name: string, arg?: unknown) {
    return Promise.all([...(this.listeners.get(name) ?? [])].map((fn) => fn(arg)));
  }
}

interface FakeUser {
  expired: boolean;
  access_token: string;
  profile: { sub: string; preferred_username: string; tier: string; roles: string[] };
}

let manager: {
  events: FakeEvents;
  user: FakeUser;
  getUser: ReturnType<typeof vi.fn>;
  signinSilent: ReturnType<typeof vi.fn>;
  signinRedirect: ReturnType<typeof vi.fn>;
  signoutRedirect: ReturnType<typeof vi.fn>;
  stopSilentRenew: ReturnType<typeof vi.fn>;
};

vi.mock("../config", () => ({
  loadConfig: () => Promise.resolve({ publicURL: "http://x", authority: "http://x/auth", clientId: "hail-web" }),
}));

vi.mock("./oidc", async (importActual) => ({
  ...(await importActual<typeof import("./oidc")>()),
  createUserManager: () => manager,
}));

function newManager() {
  const user: FakeUser = {
    expired: false,
    access_token: "tok-valid",
    profile: { sub: "u1", preferred_username: "demo-rider-1", tier: "beta", roles: ["rider"] },
  };
  manager = {
    events: new FakeEvents(),
    user,
    getUser: vi.fn(() => Promise.resolve(user)),
    signinSilent: vi.fn(),
    signinRedirect: vi.fn(() => Promise.resolve()),
    // Like oidc-client-ts, removes the stored user (firing unloaded) before navigating.
    signoutRedirect: vi.fn(async () => {
      await manager.events.emit("unloaded");
    }),
    stopSilentRenew: vi.fn(),
  };
}

const probe: { token?: () => Promise<string>; refresh?: () => Promise<string> } = {};
const token = () => probe.token!();

function Probe() {
  const { status, renewing, accessToken } = useAuth();
  useEffect(() => {
    probe.token = accessToken;
    probe.refresh = () => accessToken({ refresh: true });
  }, [accessToken]);
  return (
    <p>
      status:{status} renewing:{String(renewing)}
    </p>
  );
}

async function mount() {
  const view = render(
    <AuthProvider>
      <Probe />
    </AuthProvider>,
  );
  await act(() => vi.advanceTimersByTimeAsync(0));
  return view;
}

const networkError = () => new Error("Network Error");
const invalidGrant = () => new ErrorResponse({ error: "invalid_grant" });

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  vi.spyOn(console, "warn").mockImplementation(() => {});
  newManager();
  window.history.pushState({}, "", "/ride?x=1");
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("AuthProvider renew handling", () => {
  it("keeps the session on a transient renew failure and retries with backoff", async () => {
    await mount();
    expect(screen.getByText(/status:authenticated/)).toBeInTheDocument();
    manager.signinSilent.mockRejectedValueOnce(networkError()).mockResolvedValue(manager.user);

    await act(() => manager.events.emit("renewError", networkError()));

    expect(manager.signinRedirect).not.toHaveBeenCalled();
    expect(screen.getByText(/status:authenticated/)).toBeInTheDocument();
    await expect(token()).resolves.toBe("tok-valid");

    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(manager.signinSilent).toHaveBeenCalledTimes(1);
  });

  it("redirects to login, keeping the route, when the token expired and renew is rejected", async () => {
    await mount();
    manager.user.expired = true;
    manager.signinSilent.mockRejectedValue(invalidGrant());

    await act(() => manager.events.emit("expired"));
    await act(() => vi.advanceTimersByTimeAsync(0));

    expect(manager.signinRedirect).toHaveBeenCalledWith({ state: { returnTo: "/ride?x=1" } });
  });

  it("does not redirect on an auth error while the token is still valid", async () => {
    await mount();

    await act(() => manager.events.emit("renewError", invalidGrant()));

    expect(manager.signinRedirect).not.toHaveBeenCalled();
    await expect(token()).resolves.toBe("tok-valid");
  });

  it("retries a network error near expiry instead of logging out", async () => {
    await mount();
    manager.user.expired = true;
    manager.signinSilent.mockRejectedValueOnce(networkError()).mockResolvedValue(manager.user);

    await act(() => manager.events.emit("expired"));
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(manager.signinSilent).toHaveBeenCalledTimes(1);
    expect(manager.signinRedirect).not.toHaveBeenCalled();

    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(manager.signinSilent).toHaveBeenCalledTimes(2);
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });

  it("caps the backoff", async () => {
    await mount();
    manager.user.expired = true;
    manager.signinSilent.mockRejectedValue(networkError());

    await act(() => manager.events.emit("expired"));
    for (const delay of [2_000, 4_000, 8_000, 16_000, 30_000, 30_000]) {
      await act(() => vi.advanceTimersByTimeAsync(delay));
    }

    expect(manager.signinSilent).toHaveBeenCalledTimes(7);
  });

  it("shares one renew across concurrent accessToken calls", async () => {
    await mount();
    manager.user.expired = true;
    let resolve!: (u: FakeUser) => void;
    manager.signinSilent.mockReturnValue(new Promise<FakeUser>((r) => (resolve = r)));

    const calls = Array.from({ length: 5 }, () => token());
    await act(() => vi.advanceTimersByTimeAsync(0));
    manager.user.expired = false;
    manager.user.access_token = "tok-new";
    resolve(manager.user);

    await expect(Promise.all(calls)).resolves.toEqual(Array(5).fill("tok-new"));
    expect(manager.signinSilent).toHaveBeenCalledTimes(1);
  });

  it("renews a still-valid token when asked to refresh", async () => {
    await mount();
    manager.signinSilent.mockResolvedValue({ ...manager.user, access_token: "tok-refreshed" });

    await expect(token()).resolves.toBe("tok-valid");
    await expect(probe.refresh!()).resolves.toBe("tok-refreshed");
    expect(manager.signinSilent).toHaveBeenCalledTimes(1);
  });

  it("stops retrying after a successful renew", async () => {
    await mount();
    manager.signinSilent.mockRejectedValue(networkError());
    await act(() => manager.events.emit("renewError", networkError()));

    await act(() => manager.events.emit("loaded", manager.user));
    await act(() => vi.advanceTimersByTimeAsync(60_000));

    expect(manager.signinSilent).not.toHaveBeenCalled();
  });

  it("stops retrying after logout", async () => {
    await mount();
    manager.signinSilent.mockRejectedValue(networkError());
    await act(() => manager.events.emit("renewError", networkError()));

    await act(() => manager.events.emit("unloaded"));
    await act(() => vi.advanceTimersByTimeAsync(60_000));

    expect(manager.signinSilent).not.toHaveBeenCalled();
  });

  it("treats a 5xx ErrorResponse as transient and reports renewing", async () => {
    await mount();
    manager.user.expired = true;
    manager.signinSilent.mockRejectedValue(new ErrorResponse({ error: "server_error" }));

    await act(() => manager.events.emit("expired"));
    await act(() => vi.advanceTimersByTimeAsync(0));

    expect(manager.signinRedirect).not.toHaveBeenCalled();
    expect(screen.getByText(/renewing:true/)).toBeInTheDocument();

    manager.signinSilent.mockResolvedValue(manager.user);
    await act(() => manager.events.emit("loaded", manager.user));
    expect(screen.getByText(/renewing:false/)).toBeInTheDocument();
  });

  it("leaves renewing false on a transient failure with a valid token", async () => {
    await mount();

    await act(() => manager.events.emit("renewError", networkError()));

    expect(screen.getByText(/renewing:false/)).toBeInTheDocument();
  });

  it("ignores a failure handler that was overtaken by a load during getUser", async () => {
    await mount();
    manager.user.expired = true;
    let release!: () => void;
    manager.getUser.mockImplementationOnce(
      () => new Promise((r) => (release = () => r(manager.user))),
    );
    manager.signinSilent.mockRejectedValue(networkError());

    const failing = manager.events.emit("renewError", networkError());
    await act(() => manager.events.emit("loaded", manager.user));
    release();
    await act(() => failing);
    await act(() => vi.advanceTimersByTimeAsync(60_000));

    expect(manager.signinSilent).not.toHaveBeenCalled();
    expect(screen.getByText(/renewing:false/)).toBeInTheDocument();
  });

  it("removes every listener and stops renewal on unmount", async () => {
    const { unmount } = await mount();
    expect(manager.events.count()).toBe(4);

    unmount();

    expect(manager.events.count()).toBe(0);
    expect(manager.stopSilentRenew).toHaveBeenCalled();
  });

  it("does not send a signed-out rider back to Keycloak login", async () => {
    const out: { logout?: () => Promise<void> } = {};
    function Logout() {
      const { logout } = useAuth();
      useEffect(() => {
        out.logout = logout;
      }, [logout]);
      return null;
    }
    render(
      <AuthProvider>
        <Logout />
        <RequireAuth>
          <p>app</p>
        </RequireAuth>
      </AuthProvider>,
    );
    await act(() => vi.advanceTimersByTimeAsync(0));
    expect(screen.getByText("app")).toBeInTheDocument();

    await act(() => out.logout!());

    expect(manager.signoutRedirect).toHaveBeenCalled();
    expect(manager.signinRedirect).not.toHaveBeenCalled();
  });
});
