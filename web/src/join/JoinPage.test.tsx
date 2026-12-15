import { act, fireEvent, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { GuestTokens } from "../api/join";
import * as guestSession from "../auth/guestSession";
import { renderRoutes } from "../test/router";
import { json } from "../trips/fixtures";
import { JoinPage } from "./JoinPage";

const fetchMock = vi.fn<typeof fetch>();

const EXPIRED = "This join code has expired. Ask the presenter for the current code.";
const FULL = "This ride is full right now. Try again in a little while.";

function tokens(n: number): GuestTokens {
  return {
    accessToken: `tok-${n}`,
    refreshToken: `ref-${n}`,
    expiresIn: 300,
    refreshExpiresIn: 14_400,
    guest: { id: `g${n}`, name: "Guest 7F3A", tier: "standard" },
  };
}

const error = (status: number, code: string, headers?: Record<string, string>) =>
  new Response(JSON.stringify({ error: { code, message: code } }), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });

const calls = (path: string) => fetchMock.mock.calls.filter(([p]) => String(p) === path);

function renderJoin(code: string | undefined) {
  return renderRoutes("/join", [
    { path: "/join", component: () => <JoinPage code={code} /> },
    { path: "/ride", component: () => <p>Ride page</p> },
  ]);
}

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
  vi.spyOn(console, "warn").mockImplementation(() => {});
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("JoinPage", () => {
  it("joins with the code and lands in /ride as the new guest", async () => {
    fetchMock.mockResolvedValueOnce(json(tokens(1)));
    const router = renderJoin("J9SGRJ");

    await userEvent.click(await screen.findByRole("button", { name: "Start riding" }));

    expect(await screen.findByText("Ride page")).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/ride");
    expect(JSON.parse(String(calls("/api/join")[0]![1]!.body))).toEqual({ code: "J9SGRJ" });
    expect(guestSession.load()).toMatchObject({ ended: false, code: "J9SGRJ", accessToken: "tok-1" });
  });

  it("resumes a stored guest that refreshes, without joining again", async () => {
    guestSession.save(tokens(1), "OLDCDE");
    fetchMock.mockResolvedValueOnce(json(tokens(2)));
    renderJoin("J9SGRJ");

    expect(await screen.findByText("Ride page")).toBeInTheDocument();
    expect(calls("/api/join/refresh")).toHaveLength(1);
    expect(calls("/api/join")).toHaveLength(0);
    expect(guestSession.load()).toMatchObject({ accessToken: "tok-2", code: "OLDCDE" });

    // The resume check must not use up the new token's one forced refresh.
    fetchMock.mockResolvedValueOnce(json(tokens(3)));
    await expect(guestSession.accessToken({ refresh: true })).resolves.toBe("tok-3");
  });

  it("offers to join again when the stored guest's session has ended", async () => {
    guestSession.save(tokens(1), "OLDCDE");
    fetchMock.mockResolvedValueOnce(error(401, "session_ended"));
    renderJoin("J9SGRJ");

    expect(await screen.findByRole("button", { name: "Start riding" })).toBeEnabled();
    expect(calls("/api/join")).toHaveLength(0);
  });

  it("shows the expired message for an invalid code", async () => {
    fetchMock.mockResolvedValueOnce(error(403, "invalid_code"));
    renderJoin("OLDCDE");

    await userEvent.click(await screen.findByRole("button", { name: "Start riding" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(EXPIRED);
    expect(screen.queryByRole("button", { name: "Start riding" })).not.toBeInTheDocument();
    expect(guestSession.load()).toBeNull();
  });

  it("shows the expired message when the link has no code", async () => {
    renderJoin(undefined);

    expect(await screen.findByRole("alert")).toHaveTextContent(EXPIRED);
    expect(screen.queryByRole("button", { name: "Start riding" })).not.toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("says the ride is full when the guest cap is reached, and lets the visitor retry", async () => {
    fetchMock.mockResolvedValueOnce(error(409, "guest_cap_reached")).mockResolvedValueOnce(json(tokens(1)));
    renderJoin("J9SGRJ");

    await userEvent.click(await screen.findByRole("button", { name: "Start riding" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(FULL);

    await userEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(await screen.findByText("Ride page")).toBeInTheDocument();
  });

  it("asks the visitor to retry when join is unreachable", async () => {
    fetchMock.mockRejectedValueOnce(new TypeError("Failed to fetch"));
    renderJoin("J9SGRJ");

    await userEvent.click(await screen.findByRole("button", { name: "Start riding" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("We couldn't reach Hail. Check your connection and try again.");
    expect(screen.getByRole("button", { name: "Try again" })).toBeEnabled();
  });

  it("waits out a rate limit with the button busy, then retries", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    fetchMock.mockResolvedValueOnce(error(429, "rate_limited", { "Retry-After": "2" })).mockResolvedValueOnce(json(tokens(1)));
    renderJoin("J9SGRJ");
    await act(() => vi.advanceTimersByTimeAsync(0));

    fireEvent.click(screen.getByRole("button", { name: "Start riding" }));
    await act(() => vi.advanceTimersByTimeAsync(0));

    const busy = screen.getByRole("button", { name: "Joining" });
    expect(busy).toHaveAttribute("aria-busy", "true");
    expect(busy).toBeDisabled();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(calls("/api/join")).toHaveLength(1);

    await act(() => vi.advanceTimersByTimeAsync(1_900));
    expect(calls("/api/join")).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(100));

    expect(calls("/api/join")).toHaveLength(2);
    expect(screen.getByText("Ride page")).toBeInTheDocument();
  });
});
