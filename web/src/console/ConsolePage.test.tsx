import { screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { JoinCode } from "../api/join";
import { renderRoutes } from "../test/router";
import { json } from "../trips/fixtures";
import type { EvidenceView, PreflightReport } from "./api";
import { ConsolePage } from "./ConsolePage";

let roles: string[];
vi.mock("../auth/AuthProvider", () => ({
  useAuth: () => ({ user: { id: "u1", name: "Demo Ops", tier: "standard", roles }, mode: "oidc", logout: vi.fn() }),
}));

vi.mock("../map/MapView", () => ({ MapView: ({ children }: { children: ReactNode }) => children, useMap: () => null }));
vi.mock("maplibre-gl", () => ({ Marker: class {} }));

const fetchMock = vi.fn<typeof fetch>();

const evidence: EvidenceView = {
  counters: { activeTrips: 8, drivers: 20, eventsPerSecond: 9 },
  tiles: { tripsPerMinute: 4, http4xxPerMinute: 0, http5xxPerMinute: 0 },
  scenarios: {
    quotes: { v1: 0, v2: 0 },
    quotesByTier: { standard: { v1: 0, v2: 0 }, beta: { v1: 0, v2: 0 } },
    mirror: { etaP50Seconds: { v1: null, v2: null }, mirroredPerMinute: null },
    matching: { searching: 0, timeToMatchP50Ms: null, matchFailuresPerMinute: 0, matchSuccessRate: null, retriesPerMinute: null, ejectionsActive: null },
    egress: { capturesPerMinute: 0, exfil: null },
    probes: {},
    replay: { rebuilding: null, lastReplay: null },
  },
};

const preflight: PreflightReport = { ok: true, checks: [], at: "2026-12-24T10:00:00Z" };
const joinCode: JoinCode = { code: "J9SGRJ", joinUrl: "https://hail.example.com/join?code=J9SGRJ", guests: 1, cap: 100 };

function mockOpsFetch() {
  fetchMock.mockImplementation((input) => {
    const path = String(input);
    if (path === "/api/ops/scenarios") return Promise.resolve(json([]));
    if (path === "/api/ops/evidence") return Promise.resolve(json(evidence));
    if (path === "/api/ops/preflight") return Promise.resolve(json(preflight));
    if (path === "/api/join/code") return Promise.resolve(json(joinCode));
    if (path === "/api/query/ops/stream" || path === "/api/ops/feed") return new Promise(() => {});
    if (path === "https://hail.example.com") return Promise.resolve(new Response(null));
    throw new Error(`unexpected fetch: ${path}`);
  });
}

function renderConsole() {
  return renderRoutes("/ops", [
    { path: "/ops", component: ConsolePage },
    { path: "/ride", component: () => <p>Ride page</p> },
  ]);
}

beforeEach(() => {
  roles = ["ops"];
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("ConsolePage", () => {
  it("shows Presenter access only for a non-ops user and makes no ops request", async () => {
    roles = ["rider"];
    renderConsole();

    expect(await screen.findByText("Presenter access only")).toBeInTheDocument();
    expect(screen.queryByText(/join code/)).not.toBeInTheDocument();
    // The .ops wrapper lays the message out as it does on /ops/join.
    expect(document.querySelector(".ops .ops__state")).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("renders the grid's map, rail and strip slots for an ops user", async () => {
    mockOpsFetch();
    renderConsole();

    expect(await screen.findByRole("banner")).toBeInTheDocument();
    expect(document.querySelector('[data-slot="map"]')).toBeInTheDocument();
    expect(document.querySelector('[data-slot="rail"]')).toBeInTheDocument();
    expect(document.querySelector('[data-slot="strip"]')).toBeInTheDocument();
  });
});
