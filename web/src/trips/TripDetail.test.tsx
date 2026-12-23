import { useParams } from "@tanstack/react-router";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HistoryRide } from "../api/history";
import { renderRoutes } from "../test/router";
import { historyRide, json } from "./fixtures";
import { formatTime, formatWhen } from "./format";
import { TripDetail } from "./TripDetail";
import { TripList } from "./TripList";

let userId: string;
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ user: { id: userId } }) }));

vi.mock("../map/MapView", () => ({
  MapView: ({ children }: { children?: ReactNode }) => <div data-testid="map">{children}</div>,
  useMap: () => null,
}));
vi.mock("../map/RouteLine", () => ({
  RouteLine: ({ muted }: { muted?: boolean }) => <div data-testid="route-line" data-muted={String(!!muted)} />,
}));
vi.mock("../map/PlacePin", () => ({
  PlacePin: ({ kind }: { kind: string }) => <div data-testid={`pin-${kind}`} />,
  PlaceOrigin: () => null,
}));

const fetchMock = vi.fn<typeof fetch>();

const OSRM_OK = {
  code: "Ok",
  routes: [{ geometry: { type: "LineString", coordinates: [[-122.3934, 37.7955], [-122.4807, 37.7685]] }, distance: 5150, duration: 900 }],
};

function serve(ride: HistoryRide | Response, route: unknown = OSRM_OK) {
  fetchMock.mockImplementation((input) => {
    const path = String(input);
    if (path.startsWith("/api/history/rides?")) return Promise.resolve(json({ rides: ride instanceof Response ? [] : [ride] }));
    if (path.startsWith("/api/history/rides/")) return Promise.resolve(ride instanceof Response ? ride : json(ride));
    if (path.startsWith("/api/route/")) return Promise.resolve(route instanceof Response ? route : json(route));
    return Promise.reject(new Error(`unexpected ${path}`));
  });
}

const routeCalls = () => fetchMock.mock.calls.filter(([p]) => String(p).startsWith("/api/route/"));

function DetailFromParams() {
  const { tripId } = useParams({ strict: false });
  return <TripDetail tripId={tripId!} />;
}

function renderDetail(initial = "/trips/t1") {
  return renderRoutes(initial, [
    { path: "/trips", component: TripList },
    { path: "/trips/$tripId", component: DetailFromParams },
  ]);
}

beforeEach(() => {
  userId = "u1";
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
  vi.spyOn(console, "warn").mockImplementation(() => {});
});

afterEach(() => {
  fetchMock.mockReset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("TripDetail", () => {
  it("never shows one rider's cached ride to the next", async () => {
    serve(historyRide({ tripId: "t1" }));
    const router = renderDetail();
    expect(await screen.findAllByText("Golden Gate Park")).not.toHaveLength(0);
    await act(() => router.navigate({ to: "/trips" }));

    userId = "u2";
    fetchMock.mockImplementation(() => new Promise(() => {}));
    await act(() => router.navigate({ to: "/trips/$tripId", params: { tripId: "t1" } }));

    expect(router.state.location.pathname).toBe("/trips/t1");
    expect(screen.queryByText("Golden Gate Park")).not.toBeInTheDocument();
  });

  it("goes back in history when opened from the list, so the list keeps its scroll position", async () => {
    serve(historyRide());
    const router = renderDetail("/trips");
    await userEvent.click(await screen.findByRole("link", { name: /Golden Gate Park/ }));
    const panel = await screen.findByRole("region", { name: "Trip" });
    await within(panel).findByRole("heading", { name: "Golden Gate Park" });
    const back = vi.spyOn(router.history, "back");

    await userEvent.click(within(panel).getByRole("link", { name: "Back to trips" }));

    expect(back).toHaveBeenCalledOnce();
    expect(await screen.findByRole("list", { name: "Past rides" })).toBeInTheDocument();
  });

  it("navigates to the list from a deep link", async () => {
    serve(historyRide());
    const router = renderDetail();
    const panel = await screen.findByRole("region", { name: "Trip" });
    await within(panel).findByRole("heading", { name: "Golden Gate Park" });
    const back = vi.spyOn(router.history, "back");

    await userEvent.click(within(panel).getByRole("link", { name: "Back to trips" }));

    expect(await screen.findByRole("list", { name: "Past rides" })).toBeInTheDocument();
    expect(back).not.toHaveBeenCalled();
    expect(router.state.location.pathname).toBe("/trips");
  });

  it("shows the route, places, times, distance, driver, fare and payment", async () => {
    serve(historyRide());
    renderDetail();

    const panel = await screen.findByRole("region", { name: "Trip" });
    expect(await within(panel).findByRole("heading", { name: "Golden Gate Park" })).toBeInTheDocument();
    expect(within(panel).getByText(formatWhen("2025-12-09T02:42:00Z"))).toBeInTheDocument();
    expect(within(panel).getByText("14 min · 3.2 mi")).toBeInTheDocument();
    expect(within(panel).getByText("Completed")).toBeInTheDocument();

    const stops = within(within(panel).getByRole("list", { name: "Route" }));
    expect(stops.getByText("Ferry Building")).toBeInTheDocument();
    expect(stops.getByText(`Picked up ${formatTime("2025-12-09T02:48:00Z")}`)).toBeInTheDocument();
    expect(stops.getByText("Golden Gate Park")).toBeInTheDocument();
    expect(stops.getByText(`Dropped off ${formatTime("2025-12-09T03:02:00Z")}`)).toBeInTheDocument();

    expect(within(panel).getByText("Ava")).toBeInTheDocument();
    expect(within(panel).getByText("Silver Toyota Prius")).toBeInTheDocument();
    expect(within(panel).getByLabelText("Plate 8ABC123")).toBeInTheDocument();

    expect(within(panel).getByText("Fare").nextElementSibling).toHaveTextContent("$18.04");
    expect(within(panel).getByText("v2")).toHaveClass("tag");
    expect(within(panel).getByText("Payment").nextElementSibling).toHaveTextContent("Paid");

    expect(await screen.findByTestId("route-line")).toHaveAttribute("data-muted", "false");
    expect(screen.getByTestId("pin-pickup")).toBeInTheDocument();
    expect(screen.getByTestId("pin-dropoff")).toBeInTheDocument();
    expect(within(panel).getByRole("link", { name: "Back to trips" })).toHaveAttribute("href", "/trips");
  });

  it("shows the pins without a route when OSRM finds none", async () => {
    serve(historyRide(), json({ code: "NoRoute", message: "Impossible route" }, 400));
    renderDetail();

    await screen.findByRole("heading", { name: "Golden Gate Park" });
    await waitFor(() => expect(routeCalls()).toHaveLength(1));
    await waitFor(() => expect(screen.getByTestId("pin-pickup")).toBeInTheDocument());
    expect(screen.getByTestId("pin-dropoff")).toBeInTheDocument();
    expect(screen.queryByTestId("route-line")).not.toBeInTheDocument();
  });

  it("labels a cancelled ride's fare as quoted and its payment as no charge", async () => {
    serve(historyRide({ status: "cancelled", startedAt: undefined, driver: undefined, paymentStatus: "none", providerRef: undefined }));
    renderDetail();

    const panel = await screen.findByRole("region", { name: "Trip" });
    expect(await within(panel).findByText("Cancelled")).toBeInTheDocument();
    expect(within(panel).getByText(`Cancelled at ${formatTime("2025-12-09T03:02:00Z")}`)).toBeInTheDocument();
    expect(within(panel).queryByText("Fare")).not.toBeInTheDocument();
    expect(within(panel).getByText("Quoted fare").nextElementSibling).toHaveTextContent("$18.04");
    expect(within(panel).getByText("Payment").nextElementSibling).toHaveTextContent("No charge");
    expect(within(panel).getByText("Pickup")).toBeInTheDocument();
    expect(within(panel).getByText("Drop-off")).toBeInTheDocument();
    expect(within(panel).queryByText(/mi$/)).not.toBeInTheDocument();
    // The planned route was never driven.
    expect(await screen.findByTestId("route-line")).toHaveAttribute("data-muted", "true");
  });

  it("explains a ride no driver took", async () => {
    serve(historyRide({ status: "no_driver", startedAt: undefined, driver: undefined, paymentStatus: "none" }));
    renderDetail();

    const panel = await screen.findByRole("region", { name: "Trip" });
    expect(await within(panel).findByText("No driver")).toBeInTheDocument();
    expect(within(panel).getByText("No driver was available")).toBeInTheDocument();
    expect(within(panel).getByText("Pickup")).toBeInTheDocument();
    expect(within(panel).getByText("Quoted fare")).toBeInTheDocument();
  });

  it("flags a failed payment", async () => {
    serve(historyRide({ paymentStatus: "failed", providerRef: undefined }));
    renderDetail();

    const panel = await screen.findByRole("region", { name: "Trip" });
    expect(await within(panel).findByText("Payment").then((el) => el.nextElementSibling)).toHaveTextContent("Payment failed");
    expect(within(panel).getAllByText("Payment failed")).toHaveLength(2);
  });

  it("says it couldn't find a ride that is not the rider's, with a link back", async () => {
    serve(json({ error: { code: "not_found", message: "ride not found" } }, 404));
    renderDetail();

    expect(await screen.findByRole("heading", { name: "We couldn't find that ride" })).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Back to trips" }).at(-1)).toHaveAttribute("href", "/trips");
    expect(routeCalls()).toHaveLength(0);
  });

  it("offers a retry when the ride fails to load", async () => {
    serve(json({ error: { code: "internal", message: "boom" } }, 500));
    renderDetail();

    expect(await screen.findByRole("heading", { name: "We couldn't load this ride" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Try again" })).toBeInTheDocument();
  });
});
