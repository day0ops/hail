import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTokenProvider } from "../api/client";
import { queryWrapper } from "../test/query";
import { PlaceSearch, SEARCH_DEBOUNCE_MS } from "./PlaceSearch";

const fetchMock = vi.fn<typeof fetch>();

const results = [
  { label: "Ferry Building", kind: "poi", category: "attraction", lat: 37.7955, lng: -122.3934 },
  { label: "Ferry Building", kind: "poi", category: "attraction", lat: 37.7956, lng: -122.3935 },
  { label: "Ferry Alcatraz", kind: "poi", category: "ferry_terminal", lat: 37.807, lng: -122.4042 },
];

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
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

// user-event waits on setTimeout internally, which fake timers would stall,
// so these tests drive the input with fireEvent.
function setup(near?: { lat: number; lng: number }) {
  const onSelect = vi.fn();
  render(<PlaceSearch label="Drop-off" placeholder="Where to?" value={null} onSelect={onSelect} near={near} />, {
    wrapper: queryWrapper(),
  });
  const input = screen.getByRole("combobox", { name: "Drop-off" });
  const type = async (text: string) => {
    for (let i = 1; i <= text.length; i++) {
      fireEvent.change(input, { target: { value: text.slice(0, i) } });
      await act(() => vi.advanceTimersByTimeAsync(50));
    }
  };
  const press = (...keys: string[]) => keys.forEach((key) => fireEvent.keyDown(input, { key }));
  return { type, press, onSelect, input };
}

// TanStack Query notifies observers on a zero-delay timer, so drain those after the debounce.
const settle = async () => {
  await act(() => vi.advanceTimersByTimeAsync(SEARCH_DEBOUNCE_MS));
  await act(() => vi.advanceTimersByTimeAsync(0));
};

describe("PlaceSearch", () => {
  it("debounces typing into one search 250 ms after the last key", async () => {
    fetchMock.mockResolvedValue(json({ results }));
    const { type } = setup();

    await type("ferry");
    await act(() => vi.advanceTimersByTimeAsync(SEARCH_DEBOUNCE_MS - 51));
    expect(fetchMock).not.toHaveBeenCalled();

    await act(() => vi.advanceTimersByTimeAsync(1));
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String(fetchMock.mock.calls[0]![0])).toBe("/api/places/search?q=ferry&limit=8");
  });

  it("lists deduplicated results and picks one with the keyboard", async () => {
    fetchMock.mockResolvedValue(json({ results }));
    const { type, press, input, onSelect } = setup();

    await type("ferry");
    await settle();
    const options = screen.getAllByRole("option");
    expect(options).toHaveLength(2);
    expect(input).toHaveAttribute("aria-expanded", "true");
    expect(options[1]).toHaveTextContent("Ferry terminal");
    // The first result is highlighted, since Enter would pick it.
    expect(options[0]).toHaveAttribute("aria-selected", "true");

    press("ArrowDown");
    expect(input).toHaveAttribute("aria-activedescendant", options[1]!.id);
    expect(options[1]).toHaveAttribute("aria-selected", "true");
    press("ArrowDown");
    expect(options[0]).toHaveAttribute("aria-selected", "true");
    press("ArrowUp", "Enter");

    expect(onSelect).toHaveBeenCalledWith({ lat: 37.807, lng: -122.4042, label: "Ferry Alcatraz" });
    expect(input).toHaveValue("Ferry Alcatraz");
    expect(input).toHaveAttribute("aria-expanded", "false");
  });

  it("closes on Escape, then restores the empty value", async () => {
    fetchMock.mockResolvedValue(json({ results }));
    const { type, press, input } = setup();

    await type("ferry");
    await settle();
    press("Escape");
    expect(screen.queryAllByRole("option")).toHaveLength(0);
    press("Escape");
    expect(input).toHaveValue("");
  });

  it("shows an empty state", async () => {
    fetchMock.mockResolvedValue(json({ results: [] }));
    const { type } = setup();

    await type("zzqx");
    await settle();
    expect(screen.getByText("No places match “zzqx” in San Francisco.")).toBeVisible();
  });

  it("shows an error state when search fails", async () => {
    fetchMock.mockResolvedValue(json({ error: { code: "internal", message: "boom" } }, 500));
    const { type } = setup();

    await type("ferry");
    await settle();
    expect(screen.getByText("Search is unavailable right now. Try again in a moment.")).toBeVisible();
  });

  it("aborts a superseded search", async () => {
    fetchMock.mockImplementation(
      (_, init) => new Promise((_, reject) => init?.signal?.addEventListener("abort", () => reject(init.signal!.reason))),
    );
    const { type } = setup();

    await type("ferry");
    await settle();
    const first = fetchMock.mock.calls[0]![1]!.signal!;
    expect(first.aborted).toBe(false);

    await type("ferry b");
    await settle();
    expect(first.aborted).toBe(true);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("highlights the first option again when new results arrive", async () => {
    fetchMock
      .mockResolvedValueOnce(json({ results }))
      .mockResolvedValueOnce(json({ results: [results[2], results[0]] }));
    const { type, press } = setup();

    await type("ferry");
    await settle();
    press("ArrowDown");
    expect(screen.getAllByRole("option")[1]).toHaveAttribute("aria-selected", "true");

    await type("ferry a");
    await settle();
    expect(screen.getAllByRole("option")[0]).toHaveAttribute("aria-selected", "true");
  });

  it("keeps distinct branches of one name and tells them apart by distance", async () => {
    const near = { lat: 37.78794, lng: -122.407549 };
    const branches = [
      { label: "Starbucks", kind: "poi", category: "cafe", lat: 37.7881, lng: -122.4075 },
      { label: "Starbucks", kind: "poi", category: "cafe", lat: 37.7936, lng: -122.3966 },
    ];
    fetchMock.mockResolvedValue(json({ results: branches }));
    const { type } = setup(near);

    await type("starbucks");
    await settle();
    expect(String(fetchMock.mock.calls[0]![0])).toBe("/api/places/search?q=starbucks&limit=8&lat=37.78794&lng=-122.40755");
    const options = screen.getAllByRole("option");
    expect(options).toHaveLength(2);
    expect(options[0]).toHaveTextContent(/Cafe · \d+ ft away/);
    expect(options[1]).toHaveTextContent(/Cafe · [\d.]+ mi away/);
  });
});
