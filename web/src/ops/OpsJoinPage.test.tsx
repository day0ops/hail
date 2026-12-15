import { act, fireEvent, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { JoinCode } from "../api/join";
import { renderRoutes } from "../test/router";
import { json } from "../trips/fixtures";
import { OpsJoinPage } from "./OpsJoinPage";

let roles: string[];
vi.mock("../auth/AuthProvider", () => ({
  useAuth: () => ({ user: { id: "u1", name: "ops", tier: "standard", roles } }),
}));

const fetchMock = vi.fn<typeof fetch>();

const code = (c: string, guests: number): JoinCode => ({
  code: c,
  joinUrl: `https://hail.example.com/join?code=${c}`,
  guests,
  cap: 100,
});

const codeCalls = () => fetchMock.mock.calls.filter(([p]) => String(p) === "/api/join/code");

function renderPage() {
  return renderRoutes("/ops/join", [
    { path: "/ops/join", component: OpsJoinPage },
    { path: "/ride", component: () => <p>Ride page</p> },
  ]);
}

beforeEach(() => {
  roles = ["ops"];
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("OpsJoinPage", () => {
  it("is presenter only", async () => {
    roles = ["rider"];
    renderPage();

    expect(await screen.findByText("Presenter access only")).toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("shows the join code and refreshes the guest count every 5 s", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
    fetchMock.mockResolvedValueOnce(json(code("J9SGRJ", 3))).mockResolvedValueOnce(json(code("J9SGRJ", 7)));
    renderPage();
    await act(() => vi.advanceTimersByTimeAsync(0));

    expect(screen.getByText("J9SGRJ")).toBeInTheDocument();
    expect(screen.getByText("3 of 100 joined")).toBeInTheDocument();

    await act(() => vi.advanceTimersByTimeAsync(4_900));
    expect(codeCalls()).toHaveLength(1);
    await act(() => vi.advanceTimersByTimeAsync(100));
    expect(codeCalls()).toHaveLength(2);

    await act(() => vi.waitFor(() => expect(screen.getByText("7 of 100 joined")).toBeInTheDocument()));
  });

  it("shows the new code after a rotate", async () => {
    fetchMock.mockImplementation((input) =>
      Promise.resolve(json(String(input) === "/api/join/code/rotate" ? code("K7PQ2M", 3) : code("J9SGRJ", 3))),
    );
    renderPage();

    await userEvent.click(await screen.findByRole("button", { name: "Rotate code" }));

    expect(await screen.findByText("K7PQ2M")).toBeInTheDocument();
    expect(screen.queryByText("J9SGRJ")).not.toBeInTheDocument();
  });

  it("keeps the rotated code when a poll that started before the rotate lands after it", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
    let releasePoll!: () => void;
    fetchMock
      .mockResolvedValueOnce(json(code("J9SGRJ", 3)))
      .mockImplementationOnce(() => new Promise((r) => (releasePoll = () => r(json(code("J9SGRJ", 4))))))
      .mockResolvedValueOnce(json(code("K7PQ2M", 4)))
      .mockResolvedValue(json(code("K7PQ2M", 5)));
    renderPage();
    await act(() => vi.waitFor(() => expect(screen.getByText("J9SGRJ")).toBeInTheDocument()));

    await act(() => vi.advanceTimersByTimeAsync(5_000));
    expect(codeCalls()).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Rotate code" }));
    await act(() => vi.waitFor(() => expect(screen.getByText("K7PQ2M")).toBeInTheDocument()));
    releasePoll();
    await act(() => vi.advanceTimersByTimeAsync(0));

    expect(screen.getByText("K7PQ2M")).toBeInTheDocument();
    expect(screen.queryByText("J9SGRJ")).not.toBeInTheDocument();
  });

  it("offers a retry when the code cannot load", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    fetchMock.mockResolvedValueOnce(json({ error: { code: "internal", message: "x" } }, 500)).mockResolvedValueOnce(json(code("J9SGRJ", 0)));
    renderPage();

    expect(await screen.findByText("We couldn't load the join code")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Try again" }));

    expect(await screen.findByText("J9SGRJ")).toBeInTheDocument();
  });
});
