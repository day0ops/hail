import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MatchingPanel, NoDriverPanel, STILL_SEARCHING_MS } from "./MatchingPanel";
import type { TripView } from "./types";

const NOW = Date.parse("2026-12-15T10:00:00Z");

const trip = {
  id: "t1",
  state: "Requested",
  version: 1,
  pickup: { lat: 37.7955, lng: -122.3934, label: "Ferry Building" },
  dropoff: { lat: 37.7685, lng: -122.4807, label: "Golden Gate Park" },
  fareCents: 1734,
  currency: "USD",
  requestedAt: new Date(NOW).toISOString(),
} as TripView;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  vi.setSystemTime(NOW);
});

afterEach(() => {
  vi.useRealTimers();
});

describe("MatchingPanel", () => {
  it("says it is still searching 10 s after the request", async () => {
    render(<MatchingPanel trip={trip} onCancel={vi.fn()} />);
    expect(screen.getByRole("heading")).toHaveTextContent("Finding your driver");

    await act(() => vi.advanceTimersByTimeAsync(STILL_SEARCHING_MS - 1));
    expect(screen.getByRole("heading")).toHaveTextContent("Finding your driver");
    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(screen.getByRole("heading")).toHaveTextContent("Still searching");
  });

  it("counts from requestedAt, so a reload mid-search keeps the right message", () => {
    vi.setSystemTime(NOW + 15_000);
    render(<MatchingPanel trip={trip} onCancel={vi.fn()} />);
    act(() => vi.advanceTimersByTime(0));
    expect(screen.getByRole("heading")).toHaveTextContent("Still searching");
  });
});

describe("NoDriverPanel", () => {
  it("offers a new ride on the same route", () => {
    const onRetry = vi.fn();
    render(<NoDriverPanel trip={{ ...trip, state: "NoDriverFound" }} onRetry={onRetry} onChangeRoute={vi.fn()} />);
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(onRetry).toHaveBeenCalled();
  });
});
