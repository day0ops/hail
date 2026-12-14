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

vi.mock("../auth/AuthProvider", () => ({
  useAuth: () => ({ user, logout }),
}));


async function renderNav() {
  const root = createRootRoute({ component: TopNav });
  const ride = createRoute({ getParentRoute: () => root, path: "/ride" });
  const router = createRouter({
    routeTree: root.addChildren([ride]),
    history: createMemoryHistory({ initialEntries: ["/ride"] }),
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
  localStorage.setItem("hail.theme", "soft");
});

describe("TopNav", () => {
  it("renders the brand, the active Ride link and a disabled Trips", async () => {
    await renderNav();

    expect(screen.getByRole("link", { name: "Hail" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Ride" })).toHaveAttribute("aria-current", "page");
    const trips = screen.getByRole("link", { name: /Trips/ });
    expect(trips).toHaveAttribute("aria-disabled", "true");
    expect(trips).toHaveTextContent("Soon");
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
    await userEvent.click(screen.getByRole("menuitem", { name: "Log out" }));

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
});
