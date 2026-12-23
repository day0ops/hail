import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HistoryPage } from "../api/history";
import { renderRoutes } from "../test/router";
import { historyRide, json } from "./fixtures";
import { formatWhen } from "./format";
import { TripList } from "./TripList";

let userId: string;
vi.mock("../auth/AuthProvider", () => ({ useAuth: () => ({ user: { id: userId } }) }));

const fetchMock = vi.fn<typeof fetch>();

/** IntersectionObserver stand-in: scrollToEnd() reports every observed sentinel as visible. */
const observers = new Set<StubObserver>();
class StubObserver {
  target: Element | null = null;
  constructor(
    private readonly cb: IntersectionObserverCallback,
    readonly options?: IntersectionObserverInit,
  ) {
    observers.add(this);
  }
  observe(el: Element) {
    this.target = el;
  }
  unobserve() {}
  disconnect() {
    observers.delete(this);
  }
  takeRecords() {
    return [];
  }
  fire() {
    if (!this.target) return;
    this.cb([{ isIntersecting: true, target: this.target } as IntersectionObserverEntry], this as unknown as IntersectionObserver);
  }
}

function scrollToEnd() {
  act(() => {
    for (const o of [...observers]) o.fire();
  });
}

const listCalls = () => fetchMock.mock.calls.map(([p]) => String(p)).filter((p) => p.startsWith("/api/history/rides?"));

function serve(pages: Record<string, HistoryPage | Response>) {
  fetchMock.mockImplementation((input) => {
    const url = new URL(String(input), "http://hail.test");
    const page = pages[url.searchParams.get("cursor") ?? ""];
    if (!page) return Promise.reject(new Error(`unexpected ${url}`));
    return Promise.resolve(page instanceof Response ? page : json(page));
  });
}

function renderList() {
  return renderRoutes("/trips", [
    { path: "/trips", component: TripList },
    { path: "/trips/$tripId", component: () => <p>Trip detail</p> },
    { path: "/ride", component: () => <p>Ride page</p> },
  ]);
}

beforeEach(() => {
  userId = "u1";
  vi.stubGlobal("fetch", fetchMock);
  vi.stubGlobal("IntersectionObserver", StubObserver);
});

afterEach(() => {
  fetchMock.mockReset();
  observers.clear();
  vi.unstubAllGlobals();
});

describe("TripList", () => {
  it("never shows one rider's cached rides to the next", async () => {
    serve({ "": { rides: [historyRide()] } });
    const router = renderList();
    expect(await screen.findByText("Golden Gate Park")).toBeInTheDocument();
    await act(() => router.navigate({ to: "/ride" }));

    userId = "u2";
    fetchMock.mockImplementation(() => new Promise(() => {}));
    await act(() => router.navigate({ to: "/trips" }));

    expect(await screen.findByRole("status", { name: "Loading your trips" })).toBeInTheDocument();
    expect(screen.queryByText("Golden Gate Park")).not.toBeInTheDocument();
  });

  it("lists rides newest first with date, destination, duration, fare and status", async () => {
    serve({
      "": {
        rides: [
          historyRide({ tripId: "a" }),
          historyRide({ tripId: "b", status: "cancelled", paymentStatus: "none", dropoff: { lat: 37.8, lng: -122.4, label: "Coit Tower" } }),
          historyRide({ tripId: "c", status: "no_driver", paymentStatus: "none", dropoff: { lat: 37.77, lng: -122.42, label: "Mission Dolores" } }),
          historyRide({ tripId: "d", paymentStatus: "failed", dropoff: { lat: 37.76, lng: -122.43, label: "Twin Peaks" } }),
        ],
      },
    });
    renderList();

    const rows = await screen.findAllByRole("listitem");
    expect(rows).toHaveLength(4);

    const done = within(rows[0]!);
    expect(done.getByText("Golden Gate Park")).toBeInTheDocument();
    expect(done.getByText(`${formatWhen("2025-12-09T02:42:00Z")} · 14 min`)).toBeInTheDocument();
    expect(done.getByText("$18.04")).toBeInTheDocument();
    expect(done.getByText("Completed")).toBeInTheDocument();
    expect(done.getByRole("link")).toHaveAttribute("href", "/trips/a");

    // A cancelled or unmatched ride keeps its quoted fare, which must never read as a charge.
    const cancelled = within(rows[1]!);
    expect(cancelled.getByText("Cancelled")).toBeInTheDocument();
    expect(cancelled.getByText("No charge")).toBeInTheDocument();
    expect(cancelled.queryByText("$18.04")).not.toBeInTheDocument();
    expect(cancelled.queryByText(/min/)).not.toBeInTheDocument();
    expect(within(rows[2]!).getByText("No driver")).toBeInTheDocument();
    expect(within(rows[2]!).getByText("No charge")).toBeInTheDocument();

    const failed = within(rows[3]!);
    expect(failed.getByText("Payment failed")).toBeInTheDocument();
    expect(failed.queryByText("Completed")).not.toBeInTheDocument();
    expect(failed.getByText("$18.04")).toBeInTheDocument();
  });

  it("loads the next page on scroll and stops once nextCursor is absent", async () => {
    serve({
      "": { rides: [historyRide({ tripId: "a" })], nextCursor: "c1" },
      c1: { rides: [historyRide({ tripId: "b" })], nextCursor: "c2" },
      c2: { rides: [historyRide({ tripId: "c" })] },
    });
    renderList();
    await screen.findAllByRole("listitem");
    expect(listCalls()).toEqual(["/api/history/rides?limit=15"]);
    // The list scrolls inside .trips, so that must be the root for the prefetch margin to apply.
    const [observer] = [...observers];
    expect(observer?.options?.root).toBe(document.querySelector(".trips"));
    expect(observer?.options?.rootMargin).toBe("0px 0px 480px");

    scrollToEnd();
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
    scrollToEnd();
    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(3));
    expect(await screen.findByText("That's all your rides")).toBeInTheDocument();

    scrollToEnd();
    expect(listCalls()).toEqual([
      "/api/history/rides?limit=15",
      "/api/history/rides?limit=15&cursor=c1",
      "/api/history/rides?limit=15&cursor=c2",
    ]);
  });

  it("offers a retry when a later page fails", async () => {
    serve({
      "": { rides: [historyRide({ tripId: "a" })], nextCursor: "c1" },
      c1: json({ error: { code: "internal", message: "boom" } }, 500),
    });
    renderList();
    await screen.findAllByRole("listitem");

    scrollToEnd();
    expect(await screen.findByText("We couldn't load more rides.")).toBeInTheDocument();
    serve({ "": { rides: [] }, c1: { rides: [historyRide({ tripId: "b" })] } });
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));

    await waitFor(() => expect(screen.getAllByRole("listitem")).toHaveLength(2));
  });

  it("shows an empty state with a way to book", async () => {
    serve({ "": { rides: [] } });
    renderList();

    expect(await screen.findByRole("heading", { name: "No rides yet" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Book a ride" })).toHaveAttribute("href", "/ride");
    expect(screen.queryByText("That's all your rides")).not.toBeInTheDocument();
  });

  it("shows an error with a retry when the first page fails", async () => {
    serve({ "": json({ error: { code: "internal", message: "boom" } }, 500) });
    renderList();

    expect(await screen.findByRole("heading", { name: "We couldn't load your trips" })).toBeInTheDocument();
    serve({ "": { rides: [historyRide()] } });
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));

    expect(await screen.findByText("Golden Gate Park")).toBeInTheDocument();
  });
});
