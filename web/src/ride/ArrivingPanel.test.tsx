import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ArrivingPanel } from "./ArrivingPanel";
import type { TripView } from "./types";

const trip: TripView = {
  id: "t1",
  riderId: "r1",
  riderTier: "beta",
  guest: false,
  pickup: { lat: 37.7955, lng: -122.3934, label: "Ferry Building" },
  dropoff: { lat: 37.7685, lng: -122.4807, label: "Golden Gate Park" },
  fareCents: 1734,
  currency: "USD",
  pricingVersion: "v1",
  state: "DriverAssigned",
  version: 1,
  driver: { name: "Ava Chen", rating: 4.9, car: "Toyota Prius", color: "Silver", plate: "8ABC123" },
};

describe("ArrivingPanel", () => {
  it("puts Cancel before the peek marker, so it's reachable without expanding the sheet", () => {
    render(<ArrivingPanel trip={trip} leg={{ seconds: 120, fraction: 0.4 }} onCancel={vi.fn()} />);

    const cancel = screen.getByRole("button", { name: "Cancel" });
    const peek = document.querySelector("[data-sheet-peek]");
    expect(peek).not.toBeNull();
    expect(cancel.compareDocumentPosition(peek!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("still shows the countdown, stops and driver", () => {
    render(<ArrivingPanel trip={trip} leg={{ seconds: 45, fraction: 0.8 }} onCancel={vi.fn()} />);

    expect(screen.getByRole("heading")).toHaveTextContent("Pickup in 45 sec");
    expect(screen.getByText("Ferry Building")).toBeInTheDocument();
    expect(screen.getByText("Golden Gate Park")).toBeInTheDocument();
    expect(screen.getByText("Ava")).toBeInTheDocument();
  });
});
