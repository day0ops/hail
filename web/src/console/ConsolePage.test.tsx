import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { JoinCode } from "../api/join";
import { renderRoutes } from "../test/router";
import { json } from "../trips/fixtures";
import type { EvidenceView, PreflightReport, ScenarioView } from "./api";
import { ConsolePage } from "./ConsolePage";
import { resilience } from "./rail/fixtures";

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

let listed: ScenarioView[];
let measured: EvidenceView;

function mockOpsFetch() {
  fetchMock.mockImplementation((input) => {
    const path = String(input);
    if (path === "/api/ops/scenarios") return Promise.resolve(json(listed));
    if (path === "/api/ops/evidence") return Promise.resolve(json(measured));
    if (path === "/api/ops/reset") {
      listed = [resilience()];
      measured = evidence;
      return Promise.resolve(json({ durationMs: 18_400, steps: [] }));
    }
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
  listed = [];
  measured = evidence;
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

  it("forgets the last run after a reset", async () => {
    listed = [resilience({ currentStep: 1 })];
    measured = { ...evidence, scenarios: { ...evidence.scenarios, matching: { ...evidence.scenarios.matching, searching: 3 } } };
    mockOpsFetch();
    renderConsole();
    const card = () => screen.getByRole("article", { name: "Resilience" });
    await userEvent.click(await screen.findByRole("button", { name: "Resilience" }));
    await waitFor(() => expect(within(card()).getByText(/past the threshold/)).toBeInTheDocument());

    await userEvent.click(screen.getByRole("button", { name: "Reset" }));
    await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Reset" }));
    expect(await screen.findByText("Demo reset in 18.4 s")).toBeInTheDocument();

    const toggle = screen.getByRole("button", { name: "Resilience" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(toggle);
    await waitFor(() => expect(card().querySelector(".evidence")).toBeInTheDocument());
    expect(within(card()).queryByText(/recovered|past the threshold/)).not.toBeInTheDocument();
  });
});
