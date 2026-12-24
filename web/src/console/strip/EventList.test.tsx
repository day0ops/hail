import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { StreamStatus } from "../../api/useEventStream";
import type { FeedItem } from "../api";
import { EventList } from "./EventList";

let feed: { items: FeedItem[]; status: StreamStatus };
vi.mock("../useOpsFeed", () => ({ useOpsFeed: () => feed }));

const trip = (seq: number): FeedItem => ({
  seq,
  kind: "domain",
  data: { type: "TripStarted", tripId: `${1000 + seq}-x`, guest: false, at: "2026-12-24T10:00:00Z" },
});
/** The first n events, newest first. */
const trips = (n: number) => Array.from({ length: n }, (_, i) => trip(n - i));

const ROW = 24;

beforeEach(() => {
  feed = { items: [], status: "live" };
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockReturnValue(ROW);
});
afterEach(() => vi.restoreAllMocks());

describe("without events", () => {
  it.each<[StreamStatus, RegExp]>([
    ["connecting", /^Connecting/],
    ["live", /^No events since this page opened/],
    ["reconnecting", /^Connecting/],
    ["unavailable", /^Can't reach the event feed/],
  ])("says why while %s", (status, copy) => {
    feed = { items: [], status };
    render(<EventList scenarios={undefined} />);
    expect(screen.getByText(copy)).toBeInTheDocument();
    expect(screen.queryByRole("list")).not.toBeInTheDocument();
  });
});

describe("with events", () => {
  it("lists them newest first and stays quiet while live", () => {
    feed.items = trips(2);
    render(<EventList scenarios={undefined} />);
    expect(screen.getAllByRole("listitem").map((r) => r.textContent)).toEqual([
      expect.stringMatching(/TripStarted ?trip 1002$/),
      expect.stringMatching(/TripStarted ?trip 1001$/),
    ]);
    expect(screen.queryByText(/reconnecting/i)).not.toBeInTheDocument();
  });

  it.each<StreamStatus>(["reconnecting", "unavailable"])("says the list is not live while %s", (status) => {
    feed = { items: trips(2), status };
    render(<EventList scenarios={undefined} />);
    expect(screen.getByText("Not live, reconnecting…")).toBeInTheDocument();
  });
});

describe("scrolling", () => {
  function scrolledTo(top: number) {
    feed.items = trips(20);
    const { rerender } = render(<EventList scenarios={undefined} />);
    const list = screen.getByRole("list");
    list.scrollTop = top;
    fireEvent.scroll(list);
    return { list, rerender };
  }

  it("keeps showing the newest event at the top", () => {
    const { list, rerender } = scrolledTo(0);
    feed = { ...feed, items: trips(23) };
    rerender(<EventList scenarios={[]} />);
    expect(list.scrollTop).toBe(0);
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("holds the rows in place once scrolled, and offers the way back", () => {
    const { list, rerender } = scrolledTo(48);
    feed = { ...feed, items: trips(23) };
    rerender(<EventList scenarios={[]} />);
    expect(list.scrollTop).toBe(48 + 3 * ROW);

    fireEvent.click(screen.getByRole("button", { name: "Back to newest" }));
    expect(list.scrollTop).toBe(0);
    fireEvent.scroll(list);
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });
});
