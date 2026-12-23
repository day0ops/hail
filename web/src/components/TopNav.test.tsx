import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ThemeProvider } from "../theme/ThemeProvider";
import { TopNav } from "./TopNav";

const logout = vi.fn();
let user: { id: string; name: string; tier: string; roles: string[] } | null;
let mode: "oidc" | "guest";

vi.mock("../auth/AuthProvider", () => ({
  useAuth: () => ({ user, mode, logout }),
}));


async function renderNav(path = "/ride") {
  const root = createRootRoute({ component: TopNav });
  const ride = createRoute({ getParentRoute: () => root, path: "/ride" });
  const trips = createRoute({ getParentRoute: () => root, path: "/trips" });
  const trip = createRoute({ getParentRoute: () => root, path: "/trips/$tripId" });
  const ops = createRoute({ getParentRoute: () => root, path: "/ops" });
  const router = createRouter({
    routeTree: root.addChildren([ride, trips, trip, ops]),
    history: createMemoryHistory({ initialEntries: [path] }),
  });
  render(
    <ThemeProvider>
      <RouterProvider router={router} />
    </ThemeProvider>,
  );
  await screen.findByRole("banner");
}

beforeEach(() => {
  logout.mockReset();
  user = { id: "u1", name: "demo-rider-1", tier: "beta", roles: ["rider"] };
  mode = "oidc";
  localStorage.setItem("hail.theme", "soft");
});

describe("TopNav", () => {
  it("renders the brand and marks Ride active on /ride", async () => {
    await renderNav();

    expect(screen.getByRole("link", { name: "Hail" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Ride" })).toHaveAttribute("aria-current", "page");
    const trips = screen.getByRole("link", { name: "Trips" });
    expect(trips).toHaveAttribute("href", "/trips");
    expect(trips).not.toHaveAttribute("aria-current");
  });

  it.each(["/trips", "/trips/t1"])("marks Trips active on %s", async (path) => {
    await renderNav(path);

    expect(screen.getByRole("link", { name: "Trips" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByRole("link", { name: "Ride" })).not.toHaveAttribute("aria-current");
  });

  it("toggles the theme", async () => {
    await renderNav();

    await userEvent.click(screen.getByRole("button", { name: "Switch to Night theme" }));

    expect(document.documentElement.dataset.theme).toBe("night");
    expect(screen.getByRole("button", { name: "Switch to Soft theme" })).toBeInTheDocument();
  });

  it("logs out from the avatar menu", async () => {
    await renderNav();

    await userEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.getByText("demo-rider-1")).toBeInTheDocument();
    expect(screen.getByText("beta")).toBeInTheDocument();
    expect(screen.getAllByRole("menuitem").map((i) => i.textContent)).toEqual(["Log out"]);
    await userEvent.click(screen.getByRole("menuitem", { name: "Log out" }));

    expect(logout).toHaveBeenCalledOnce();
  });

  it("shows a guest as G with a Leave action", async () => {
    mode = "guest";
    user = { id: "g1", name: "Guest 7F3A", tier: "standard", roles: [] };
    await renderNav();

    const avatar = screen.getByRole("button", { name: "Account menu" });
    expect(avatar).toHaveTextContent(/^G$/);
    await userEvent.click(avatar);
    expect(screen.getByText("Guest 7F3A")).toBeInTheDocument();
    expect(screen.queryByRole("menuitem", { name: "Log out" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("menuitem", { name: "Leave" }));

    expect(logout).toHaveBeenCalledOnce();
  });

  it("closes the menu on Escape", async () => {
    await renderNav();

    await userEvent.click(screen.getByRole("button", { name: "Account menu" }));
    await userEvent.keyboard("{Escape}");

    expect(screen.queryByRole("menu")).not.toBeInTheDocument();
  });

  it("hides the avatar when signed out", async () => {
    user = null;
    await renderNav();

    expect(screen.queryByRole("button", { name: "Account menu" })).not.toBeInTheDocument();
  });

  it("shows Console for a user with the ops role", async () => {
    user = { id: "u1", name: "demo-ops", tier: "standard", roles: ["ops"] };
    await renderNav();

    expect(screen.getByRole("link", { name: "Console" })).toHaveAttribute("href", "/ops");
  });

  it("hides Console for a user without the ops role", async () => {
    await renderNav();

    expect(screen.queryByRole("link", { name: "Console" })).not.toBeInTheDocument();
  });
});
