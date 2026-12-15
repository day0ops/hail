import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTokenProvider } from "../api/client";
import { QuotePanel } from "./QuotePanel";
import type { TripView } from "./types";

const fetchMock = vi.fn<typeof fetch>();
const NOW = Date.parse("2026-12-15T10:00:00Z");

const pickup = { lat: 37.7955, lng: -122.3934, label: "Ferry Building" };
const dropoff = { lat: 37.7685, lng: -122.4807, label: "Golden Gate Park" };

/** A quote as the server issues it; serverNow is the server's clock, which a skewed client does not share. */
function quote(fareCents: number, token: string, ttlMs = 120_000, serverNow = Date.now()) {
  return {
    quoteToken: token,
    fareCents,
    currency: "USD",
    pricingVersion: "v2",
    expiresAt: new Date(serverNow + ttlMs).toISOString(),
    expiresInSeconds: ttlMs / 1000,
  };
}

const trip = (state: TripView["state"] = "Requested", id = "t1") =>
  ({ id, state, version: 1, pickup, dropoff, fareCents: 1804, currency: "USD" }) as TripView;

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

type Body = { tripId?: string; quoteToken?: string };
const calls = (path: string) =>
  fetchMock.mock.calls.filter(([p]) => p === path).map(([, init]) => JSON.parse(String(init?.body)) as Body);

const flush = () => act(() => vi.advanceTimersByTimeAsync(0));

/** Advances in one-second steps so React commits and re-arms effects as a browser would. */
async function run(ms: number) {
  for (let t = 0; t < ms; t += 1_000) await act(() => vi.advanceTimersByTimeAsync(1_000));
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  vi.setSystemTime(NOW);
  // The monotonic clock follows the faked wall clock, so a jump moves both, as in a throttled tab.
  vi.spyOn(performance, "now").mockImplementation(() => Date.now());
  vi.stubGlobal("fetch", fetchMock);
  vi.spyOn(console, "warn").mockImplementation(() => {});
  setTokenProvider(() => Promise.resolve("tok"));
});

afterEach(() => {
  fetchMock.mockReset();
  setTokenProvider(undefined);
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.restoreAllMocks();
});

async function mount(onTrip = vi.fn()) {
  render(<QuotePanel pickup={pickup} dropoff={dropoff} distanceMeters={9200} onTrip={onTrip} onBack={vi.fn()} />);
  await flush();
  return { onTrip, confirm: () => screen.getByRole("button", { name: /confirm ride|requesting/i }) };
}

describe("QuotePanel", () => {
  it("shows the fare, trip time and pricing version", async () => {
    fetchMock.mockResolvedValueOnce(json(quote(1804, "q1")));
    await mount();
    expect(screen.getByText("$18.04")).toBeVisible();
    expect(screen.getByText("Pricing v2")).toBeVisible();
    expect(screen.getByText("5.7 mi · about 6 min trip")).toBeVisible();
  });

  it("re-quotes a Confirm after expiry and books at once when the fare is unchanged", async () => {
    const onTrip = vi.fn();
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      .mockResolvedValueOnce(json(quote(1804, "q2")))
      .mockResolvedValueOnce(json(trip()));
    const { confirm } = await mount(onTrip);

    // Jump the clock without firing timers, like a throttled background tab.
    vi.setSystemTime(NOW + 121_000);
    fireEvent.click(confirm());
    await flush();

    expect(fetchMock.mock.calls.map(([p]) => p)).toEqual(["/api/trips/quotes", "/api/trips/quotes", "/api/trips/rides"]);
    expect(calls("/api/trips/rides")[0]!.quoteToken).toBe("q2");
    expect(onTrip).toHaveBeenCalledWith(trip());
  });

  it("stops on a changed fare after expiry and books the new fare on a second Confirm", async () => {
    const onTrip = vi.fn();
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      // Built on demand so its expiry follows the jumped clock.
      .mockImplementationOnce(() => Promise.resolve(json(quote(1950, "q2"))))
      .mockResolvedValueOnce(json(trip()));
    const { confirm } = await mount(onTrip);

    vi.setSystemTime(NOW + 121_000);
    fireEvent.click(confirm());
    await flush();

    expect(calls("/api/trips/rides")).toHaveLength(0);
    expect(onTrip).not.toHaveBeenCalled();
    expect(screen.getByText("$19.50")).toBeVisible();
    expect(screen.getByText("Price updated from $18.04.")).toBeVisible();

    fireEvent.click(confirm());
    await flush();
    expect(calls("/api/trips/rides").map((b) => b.quoteToken)).toEqual(["q2"]);
    expect(onTrip).toHaveBeenCalledWith(trip());
    expect(screen.queryByText(/Price updated/)).not.toBeInTheDocument();
  });

  it("drops the price note once a later refresh returns the same fare", async () => {
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      .mockImplementationOnce(() => Promise.resolve(json(quote(1950, "q2"))))
      .mockImplementationOnce(() => Promise.resolve(json(quote(1950, "q3"))));
    await mount();

    await act(() => vi.advanceTimersByTimeAsync(115_000));
    expect(screen.getByText("Price updated from $18.04.")).toBeVisible();

    await act(() => vi.advanceTimersByTimeAsync(115_000));
    expect(calls("/api/trips/quotes")).toHaveLength(3);
    expect(screen.getByText("$19.50")).toBeVisible();
    expect(screen.queryByText(/Price updated/)).not.toBeInTheDocument();
  });

  it("applies the same rule when the server calls the quote expired", async () => {
    const onTrip = vi.fn();
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      .mockResolvedValueOnce(json({ error: { code: "expired_quote", message: "x" } }, 400))
      .mockResolvedValueOnce(json(quote(1950, "q2")))
      .mockResolvedValueOnce(json(trip()));
    const { confirm } = await mount(onTrip);

    fireEvent.click(confirm());
    await flush();
    expect(calls("/api/trips/rides")).toHaveLength(1);
    expect(screen.getByText("Price updated from $18.04.")).toBeVisible();
    expect(onTrip).not.toHaveBeenCalled();

    fireEvent.click(confirm());
    await flush();
    expect(calls("/api/trips/rides").map((b) => b.quoteToken)).toEqual(["q1", "q2"]);
    expect(onTrip).toHaveBeenCalledWith(trip());
  });

  it("refreshes the quote on its own before it expires", async () => {
    fetchMock.mockResolvedValueOnce(json(quote(1804, "q1"))).mockResolvedValueOnce(json(quote(1804, "q2")));
    await mount();
    await act(() => vi.advanceTimersByTimeAsync(115_000));
    expect(calls("/api/trips/quotes")).toHaveLength(2);
  });

  it("sends the same tripId when Confirm is pressed twice", async () => {
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      .mockRejectedValueOnce(new TypeError("Failed to fetch"))
      .mockResolvedValueOnce(json(trip()));
    const { confirm } = await mount();

    fireEvent.click(confirm());
    await flush();
    expect(screen.getByRole("alert")).toHaveTextContent("We couldn't request your ride. Try again.");
    fireEvent.click(confirm());
    await flush();

    const [first, second] = calls("/api/trips/rides");
    expect(first!.tripId).toMatch(/^[0-9a-f-]{36}$/);
    expect(second!.tripId).toBe(first!.tripId);
  });

  it("disables Confirm while a booking is in flight", async () => {
    fetchMock.mockResolvedValueOnce(json(quote(1804, "q1"))).mockResolvedValue(json(trip()));
    const { confirm } = await mount();

    fireEvent.click(confirm());
    expect(confirm()).toBeDisabled();
    fireEvent.click(confirm());
    await flush();

    expect(calls("/api/trips/rides")).toHaveLength(1);
  });

  it("follows the current trip on 409 ride_active instead of showing an error", async () => {
    const active = trip("DriverAssigned", "t-active");
    fetchMock
      .mockResolvedValueOnce(json(quote(1804, "q1")))
      .mockResolvedValueOnce(json({ error: { code: "ride_active", message: "rider already has an active ride" }, trip: active }, 409));
    const { onTrip, confirm } = await mount();

    fireEvent.click(confirm());
    await flush();

    expect(onTrip).toHaveBeenCalledWith(active);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("explains a quote outside the service area", async () => {
    fetchMock.mockResolvedValueOnce(json({ error: { code: "outside_service_area", message: "x" } }, 400));
    await mount();
    expect(screen.getByRole("alert")).toHaveTextContent("Pickup and drop-off both need to be inside San Francisco.");
  });

  it("refreshes on the quote's lifetime, not the client wall clock, when the clock runs ahead", async () => {
    // The browser clock is 3 minutes ahead of the server, so every expiresAt is already in its past.
    vi.setSystemTime(NOW + 180_000);
    let n = 0;
    fetchMock.mockImplementation(() => Promise.resolve(json(quote(1804, `q${++n}`, 120_000, NOW))));
    await mount();

    await run(60_000);
    expect(calls("/api/trips/quotes")).toHaveLength(1);

    // One refresh per lifetime less the margin: at 115 s and 230 s.
    await run(4 * 60_000);
    expect(calls("/api/trips/quotes")).toHaveLength(3);
  });

  it("never refreshes faster than the floor, even for a quote that is already due", async () => {
    let n = 0;
    fetchMock.mockImplementation(() => Promise.resolve(json(quote(1804, `q${++n}`, 1_000))));
    await mount();

    await run(60_000);
    // 10 s floor: the first quote plus at most six refreshes in a minute.
    expect(calls("/api/trips/quotes").length).toBeLessThanOrEqual(7);
  });

  it("books a quote without re-quoting when the client clock runs ahead", async () => {
    vi.setSystemTime(NOW + 180_000);
    fetchMock.mockResolvedValueOnce(json(quote(1804, "q1", 120_000, NOW))).mockResolvedValueOnce(json(trip()));
    const { onTrip, confirm } = await mount();

    fireEvent.click(confirm());
    await flush();

    expect(fetchMock.mock.calls.map(([p]) => p)).toEqual(["/api/trips/quotes", "/api/trips/rides"]);
    expect(onTrip).toHaveBeenCalledWith(trip());
  });
});
