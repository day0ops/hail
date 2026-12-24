import { act, cleanup, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";
import type { StreamStatus } from "../../api/useEventStream";
import { renderRoutes } from "../../test/router";
import { ConsoleMap } from "./ConsoleMap";

let status: StreamStatus;
let evidence: { isSuccess: boolean; data?: unknown };
const zoomIn = vi.fn();
const zoomOut = vi.fn();

vi.mock("../useOpsFleet", () => ({ useOpsFleet: () => ({ trips: new Map(), drivers: new Map(), snapshots: 0, status }) }));
vi.mock("../useConsoleQueries", () => ({ useConsoleQueries: () => ({ evidence }) }));
vi.mock("./useFleetAnimation", () => ({ useFleetAnimation: vi.fn() }));
vi.mock("maplibre-gl", () => ({ Marker: class {} }));
const map = { zoomIn, zoomOut };
vi.mock("../../map/MapView", () => ({
  MapView: ({ children }: { children: ReactNode }) => <div className="map">{children}</div>,
  useMap: () => map,
}));

const replay = (rebuilding: boolean | null) => ({ isSuccess: true, data: { scenarios: { replay: { rebuilding, lastReplay: null } } } });

async function renderMap() {
  renderRoutes("/ops", [{ path: "/ops", component: ConsoleMap }]);
  await screen.findByText("Idle");
}

beforeEach(() => {
  status = "live";
  evidence = replay(false);
});

afterEach(() => {
  vi.useRealTimers();
  delete window.__hailExposeMap;
});

describe("ConsoleMap", () => {
  it("keeps the map slot the console grid lays out, with its legend", async () => {
    await renderMap();
    expect(document.querySelector('.console__map[data-slot="map"]')).toContainElement(screen.getByText("On a trip"));
    expect(screen.getByText("Guest rider")).toBeInTheDocument();
    expect(screen.queryByText("Rebuilding read model")).not.toBeInTheDocument();
  });

  it.each<StreamStatus>(["reconnecting", "unavailable"])("shows the rebuilding overlay once the fleet stream has been %s for 2 s", async (s) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    status = s;
    await renderMap();
    await act(() => vi.advanceTimersByTimeAsync(1_500));
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(600));
    expect(screen.getByRole("status")).toHaveTextContent("Rebuilding read model");
  });

  it("shows the rebuilding overlay while the read model replays", async () => {
    evidence = replay(true);
    await renderMap();
    expect(screen.getByRole("status")).toHaveTextContent("Rebuilding read model");
  });

  it.each([
    ["unknown", replay(null)],
    ["last known before polls started failing", { ...replay(true), isSuccess: false }],
    ["not loaded yet", { isSuccess: false }],
  ])("stays clear when the replay state is %s", async (_, e) => {
    evidence = e;
    await renderMap();
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("gives the map only to a page that asked for it, until it unmounts", async () => {
    await renderMap();
    expect(window.__hailConsoleMap).toBeUndefined();
    cleanup();

    window.__hailExposeMap = true;
    await renderMap();
    expect(window.__hailConsoleMap).toBe(map);
    cleanup();
    expect("__hailConsoleMap" in window).toBe(false);
  });

  it("zooms from its own buttons", async () => {
    await renderMap();
    await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
    await userEvent.click(screen.getByRole("button", { name: "Zoom out" }));
    expect(zoomIn).toHaveBeenCalledOnce();
    expect(zoomOut).toHaveBeenCalledOnce();
  });
});
