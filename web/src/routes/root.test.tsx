import { createMemoryHistory, createRouter, RouterProvider } from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { GuestTokens } from "../api/join";
import * as guestSession from "../auth/guestSession";
import { routeTree } from "../routeTree.gen";
import { parseSearch, stringifySearch } from "../searchParams";
import { json } from "../trips/fixtures";

const OPS_USER = {
  expired: false,
  access_token: "tok-ops",
  profile: { sub: "u-ops", preferred_username: "ops", tier: "standard", roles: ["ops"] },
};

type Listener = (u?: unknown) => void;
const listeners = new Map<string, Set<Listener>>();
const on = (name: string) => (fn: Listener) => void (listeners.get(name) ?? listeners.set(name, new Set()).get(name)!).add(fn);
const off = (name: string) => (fn: Listener) => void listeners.get(name)?.delete(fn);
let stored: typeof OPS_USER | null = null;

const manager = {
  events: {
    addUserLoaded: on("loaded"),
    removeUserLoaded: off("loaded"),
    addUserUnloaded: on("unloaded"),
    removeUserUnloaded: off("unloaded"),
    addSilentRenewError: on("renewError"),
    removeSilentRenewError: off("renewError"),
    addAccessTokenExpired: on("expired"),
    removeAccessTokenExpired: off("expired"),
  },
  getUser: vi.fn(() => Promise.resolve(stored)),
  signinRedirect: vi.fn(() => Promise.resolve()),
  // Like oidc-client-ts: stores the user and fires userLoaded before resolving.
  signinCallback: vi.fn(async () => {
    stored = OPS_USER;
    for (const fn of listeners.get("loaded") ?? []) fn(OPS_USER);
    return { ...OPS_USER, state: { returnTo: "/ops/join" } };
  }),
  stopSilentRenew: vi.fn(),
};

vi.mock("../config", () => ({
  loadConfig: () => Promise.resolve({ publicURL: "http://x", authority: "http://x/auth", clientId: "hail-web" }),
}));

vi.mock("../auth/oidc", async (importActual) => ({
  ...(await importActual<typeof import("../auth/oidc")>()),
  createUserManager: () => manager,
}));

// jsdom has no WebGL, so the console's map stays empty.
vi.mock("../map/MapView", () => ({ MapView: () => null, useMap: () => null }));

const fetchMock = vi.fn<typeof fetch>();

const guestTokens: GuestTokens = {
  accessToken: "tok-guest",
  refreshToken: "ref-guest",
  expiresIn: 300,
  refreshExpiresIn: 14_400,
  guest: { id: "g1", name: "Guest 7F3A", tier: "beta" },
};

beforeEach(() => {
  stored = null;
  listeners.clear();
  manager.signinCallback.mockClear();
  localStorage.setItem("hail.theme", "soft");
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
});

/** Renders the app's real route tree at path, signed in with roles. */
function renderAt(path: string, roles: string[]) {
  stored = { ...OPS_USER, profile: { ...OPS_USER.profile, roles } };
  fetchMock.mockImplementation(() => new Promise(() => {}));
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [path] }), parseSearch, stringifySearch });
  render(<RouterProvider router={router} />);
}

describe("root layout", () => {
  it.each(["/ops", "/ops/"])("shows only the console's own header on %s", async (path) => {
    renderAt(path, ["ops"]);

    expect(await screen.findByRole("button", { name: "Join the ride" }, { timeout: 3000 })).toBeInTheDocument();
    expect(screen.getAllByRole("banner")).toHaveLength(1);
    expect(screen.queryByRole("navigation", { name: "Primary" })).not.toBeInTheDocument();
  });

  it("keeps the app header on /ops for a rider, who gets no console", async () => {
    renderAt("/ops", ["rider"]);

    expect(await screen.findByText("Presenter access only", {}, { timeout: 3000 })).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Primary" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Account menu" })).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("keeps the app header on /ops/join", async () => {
    renderAt("/ops/join", ["ops"]);

    expect(await screen.findByRole("heading", { name: "Audience join" }, { timeout: 3000 })).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Primary" })).toBeInTheDocument();
  });

  it("completes a regular sign-in on /callback while a guest is stored, and keeps the guest", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    guestSession.save(guestTokens, "J9SGRJ");
    fetchMock.mockResolvedValue(json({ code: "K7PQ2M", joinUrl: "https://hail.example.com/join?code=K7PQ2M", guests: 1, cap: 100 }));
    const router = createRouter({
      routeTree,
      history: createMemoryHistory({ initialEntries: ["/callback?code=c&state=s"] }),
      parseSearch,
      stringifySearch,
    });
    render(<RouterProvider router={router} />);

    expect(await screen.findByText("K7PQ2M", {}, { timeout: 3000 })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/ops/join");
    expect(screen.queryByText("Sign-in did not complete.")).not.toBeInTheDocument();
    expect(manager.signinCallback).toHaveBeenCalledOnce();
    expect(new Headers(fetchMock.mock.calls[0]![1]!.headers).get("Authorization")).toBe("Bearer tok-ops");
    expect(guestSession.load()).toMatchObject({ ended: false, accessToken: "tok-guest" });
  });
});
