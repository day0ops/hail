import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { JoinCode } from "../api/join";
import { renderRoutes } from "../test/router";
import { json } from "../trips/fixtures";
import type { EvidenceView, PreflightReport } from "./api";
import { ConsoleNoticeProvider } from "./ConsoleNotice";
import { ConsoleTopBar } from "./ConsoleTopBar";

const logout = vi.fn(() => Promise.resolve());
vi.mock("../auth/AuthProvider", () => ({
  useAuth: () => ({ user: { id: "u1", name: "Demo Ops", tier: "standard", roles: ["ops"] }, mode: "oidc", logout }),
}));

const fetchMock = vi.fn<typeof fetch>();

const evidence = (eventsPerSecond: number): EvidenceView => ({
  counters: { activeTrips: 8, drivers: 20, eventsPerSecond },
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
});

type ServerReport = Omit<PreflightReport, "at">;

const preflightOk: ServerReport = { ok: true, checks: [] };
const preflightFailing: ServerReport = {
  ok: false,
  checks: [
    { name: "waypoint", ok: false, detail: "ztunnel not ready" },
    { name: "gateway", ok: true, detail: "" },
  ],
};

const joinCode: JoinCode = { code: "J9SGRJ", joinUrl: "https://hail.example.com/join?code=J9SGRJ", guests: 1, cap: 100 };

const ORIGIN = "https://hail.example.com";
const reachable = () => Promise.resolve(new Response(null));
let origin: () => Promise<Response> = reachable;

/** The server's report, stamped with a clock that agrees with the browser's. */
const report = (body: ServerReport, skewMs = 0) => Promise.resolve(json({ ...body, at: new Date(Date.now() + skewMs).toISOString() }));

/** Answers every console endpoint; a function stands in for an endpoint's whole response. */
function mockOpsFetch(
  preflight: ServerReport | (() => Promise<Response>),
  join: JoinCode | (() => Promise<Response>) = joinCode,
  measured: number | (() => Promise<Response>) = 9.4,
) {
  fetchMock.mockImplementation((input) => {
    const path = String(input);
    if (path === "/api/ops/scenarios") return Promise.resolve(json([]));
    if (path === "/api/ops/evidence") return typeof measured === "function" ? measured() : Promise.resolve(json(evidence(measured)));
    if (path === "/api/ops/preflight") return typeof preflight === "function" ? preflight() : report(preflight);
    if (path === "/api/join/code") return typeof join === "function" ? join() : Promise.resolve(json(join));
    if (path === ORIGIN) return origin();
    throw new Error(`unexpected fetch: ${path}`);
  });
}

function renderTopBar() {
  return renderRoutes("/ops", [
    {
      path: "/ops",
      component: () => (
        <ConsoleNoticeProvider>
          <ConsoleTopBar onReset={() => {}} />
        </ConsoleNoticeProvider>
      ),
    },
    { path: "/ride", component: () => <p>Ride page</p> },
    { path: "/trips", component: () => <p>Trips page</p> },
  ]);
}

const serverError = () => Promise.resolve(json({ error: { code: "internal", message: "x" } }, 500));

beforeEach(() => {
  origin = reachable;
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
  logout.mockClear();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("ConsoleTopBar", () => {
  it("shows live counters and the guest count from the join code", async () => {
    mockOpsFetch(preflightOk);
    renderTopBar();

    const activeTrips = await screen.findByText("Active trips");
    await waitFor(() => expect(activeTrips.closest(".console__counter")).toHaveTextContent("8"));
    expect(screen.getByText("Drivers").closest(".console__counter")).toHaveTextContent("20");
    expect(screen.getByText("Events/s").closest(".console__counter")).toHaveTextContent("9");
    const guests = within(screen.getByText("Guests").closest<HTMLElement>(".console__counter")!);
    expect(guests.getByText("1")).toBeInTheDocument();
    expect(guests.getByText("/ 100")).toBeInTheDocument();
  });

  it.each([
    [0, "0.0"],
    [0.4, "0.4"],
    [9.94, "9.9"],
    [9.96, "10"],
    [42.6, "43"],
  ])("shows an event rate of %s as %s", async (rate, shown) => {
    mockOpsFetch(preflightOk, joinCode, rate);
    renderTopBar();

    const counter = (await screen.findByText("Events/s")).closest<HTMLElement>(".console__counter")!;
    await waitFor(() => expect(within(counter).getByText(shown)).toBeInTheDocument());
  });

  it("stops showing old counters once a later poll fails, and recovers", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
    const live = { join: () => Promise.resolve(json(joinCode)), evidence: () => Promise.resolve(json(evidence(9.4))) };
    let answers = live;
    mockOpsFetch(preflightOk, () => answers.join(), () => answers.evidence());
    renderTopBar();
    const shown = () => [...document.querySelectorAll(".console__counter")].map((c) => c.textContent);
    const all = ["Active trips 8", "Drivers 20", "Events/s 9.4", "Guests 1/ 100"];
    await act(() => vi.waitFor(() => expect(shown()).toEqual(all)));

    answers = { join: serverError, evidence: serverError };
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    await act(() => vi.waitFor(() => expect(shown()).toEqual(["Active trips -", "Drivers -", "Events/s -", "Guests -/ -"])));

    answers = live;
    await act(() => vi.advanceTimersByTimeAsync(5_000));
    await act(() => vi.waitFor(() => expect(shown()).toEqual(all)));
  });

  it("shows Preflight ok when every check passes", async () => {
    mockOpsFetch(preflightOk);
    renderTopBar();

    expect(await screen.findByText("Preflight ok")).toBeInTheDocument();
  });

  it("says preflight is being checked until the first report arrives", async () => {
    mockOpsFetch(() => new Promise(() => {}));
    renderTopBar();

    expect(await screen.findByText("Checking preflight")).toBeInTheDocument();
    expect(screen.queryByText("Preflight ok")).not.toBeInTheDocument();
  });

  it("says preflight is unavailable when the report cannot load", async () => {
    mockOpsFetch(serverError);
    renderTopBar();

    expect(await screen.findByText("Preflight unavailable")).toBeInTheDocument();
    expect(screen.queryByText("Preflight ok")).not.toBeInTheDocument();
  });

  it("stops saying Preflight ok once a later poll fails, and recovers", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
    let answer: () => Promise<Response> = () => report(preflightOk);
    mockOpsFetch(() => answer());
    renderTopBar();
    await act(() => vi.waitFor(() => expect(screen.getByText("Preflight ok")).toBeInTheDocument()));

    answer = serverError;
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    await act(() => vi.waitFor(() => expect(screen.getByText("Preflight unavailable")).toBeInTheDocument()));
    expect(screen.queryByText("Preflight ok")).not.toBeInTheDocument();

    answer = () => report(preflightOk);
    await act(() => vi.advanceTimersByTimeAsync(30_000));
    await act(() => vi.waitFor(() => expect(screen.getByText("Preflight ok")).toBeInTheDocument()));
  });

  it("lists each failing check's name and detail in a popover", async () => {
    mockOpsFetch(preflightFailing);
    renderTopBar();

    const pill = await screen.findByRole("button", { name: "Preflight: 1 failing" });
    expect(screen.queryByText("ztunnel not ready")).not.toBeInTheDocument();
    expect(pill).toHaveAttribute("aria-expanded", "false");

    await userEvent.click(pill);

    const popover = screen.getByRole("region", { name: "Failing preflight checks" });
    expect(pill).toHaveAttribute("aria-expanded", "true");
    expect(pill).toHaveAttribute("aria-controls", popover.id);
    expect(within(popover).getByText("waypoint")).toBeInTheDocument();
    expect(within(popover).getByText("ztunnel not ready")).toBeInTheDocument();
  });

  it("counts and lists browser failures with the server's", async () => {
    origin = () => Promise.reject(new TypeError("Failed to fetch"));
    mockOpsFetch(() => report(preflightFailing, 60_000));
    renderTopBar();

    await userEvent.click(await screen.findByRole("button", { name: "Preflight: 3 failing" }));

    expect(screen.getByText("waypoint")).toBeInTheDocument();
    expect(screen.getByText("browser-clock")).toBeInTheDocument();
    expect(screen.getByText("Browser clock is 60 s behind the server")).toBeInTheDocument();
    expect(screen.getByText("browser-public-url")).toBeInTheDocument();
    expect(screen.getByText(`Can't reach ${ORIGIN} from this browser`)).toBeInTheDocument();
  });

  it("does not say Preflight ok when only a browser check fails", async () => {
    origin = () => Promise.reject(new TypeError("Failed to fetch"));
    mockOpsFetch(preflightOk);
    renderTopBar();

    expect(await screen.findByRole("button", { name: "Preflight: 1 failing" })).toBeInTheDocument();
    expect(screen.queryByText("Preflight ok")).not.toBeInTheDocument();
  });

  it("keeps checking while a browser check has not finished", async () => {
    origin = () => new Promise(() => {});
    mockOpsFetch(preflightFailing);
    renderTopBar();

    await waitFor(() => expect(fetchMock.mock.calls.map(([p]) => String(p))).toContain(ORIGIN));
    expect(screen.getByText("Checking preflight")).toBeInTheDocument();
  });

  it("opens the join overlay from Join the ride, Escape closes it and returns focus", async () => {
    mockOpsFetch(preflightOk);
    renderTopBar();

    const joinBtn = await screen.findByRole("button", { name: "Join the ride" });
    await userEvent.click(joinBtn);

    const dialog = await screen.findByRole("dialog", { name: "Join the ride" });
    expect(within(dialog).getByRole("region", { name: "Audience join" })).toBeInTheDocument();
    expect(screen.getByText("J9SGRJ")).toBeInTheDocument();

    await userEvent.keyboard("{Escape}");

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(joinBtn).toHaveFocus();
  });

  it("offers a retry in the join overlay when the code cannot load", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    let answer = serverError;
    mockOpsFetch(preflightOk, () => answer());
    renderTopBar();
    await userEvent.click(await screen.findByRole("button", { name: "Join the ride" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("We couldn't load the join code");
    answer = () => Promise.resolve(json(joinCode));
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));

    expect(await screen.findByText("J9SGRJ")).toBeInTheDocument();
  });

  it("leads to Ride and Trips and logs out from the avatar menu", async () => {
    mockOpsFetch(preflightOk);
    const router = renderTopBar();

    const avatar = await screen.findByRole("button", { name: "Account menu" });
    expect(avatar).toHaveTextContent(/^DO$/);
    await userEvent.click(avatar);
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual(["Ride", "Trips", "Log out"]);
    expect(screen.getByRole("menuitem", { name: "Ride" })).toHaveAttribute("href", "/ride");
    await userEvent.click(screen.getByRole("menuitem", { name: "Log out" }));
    expect(logout).toHaveBeenCalledOnce();

    await userEvent.click(screen.getByRole("menuitem", { name: "Trips" }));
    expect(await screen.findByText("Trips page")).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/trips");
  });

  it.each([
    ["Reset", "Reset the demo?"],
    ["End session", "End the session?"],
  ])("asks before %s, and Cancel sends nothing", async (name, title) => {
    mockOpsFetch(preflightOk);
    renderTopBar();
    const button = await screen.findByRole("button", { name });
    await userEvent.click(button);

    const dialog = screen.getByRole("dialog", { name: title });
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(button).toHaveFocus();
    expect(fetchMock.mock.calls.filter(([, init]) => init?.method === "POST")).toEqual([]);
  });
});
