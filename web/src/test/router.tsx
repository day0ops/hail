import { createMemoryHistory, createRootRoute, createRoute, createRouter, Outlet, RouterProvider } from "@tanstack/react-router";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";
import { ThemeProvider } from "../theme/ThemeProvider";
import { parseSearch, stringifySearch } from "../searchParams";
import { queryWrapper } from "./query";

/**
 * Renders a memory router at `initial` with the given flat routes, the theme
 * and a fresh QueryClient, for pages that use links or route params. Returns the router.
 */
export function renderRoutes(initial: string, routes: { path: string; component: () => ReactNode }[]) {
  const root = createRootRoute({ component: Outlet });
  const children = routes.map(({ path, component }) => createRoute({ getParentRoute: () => root, path, component }));
  const router = createRouter({
    routeTree: root.addChildren(children),
    history: createMemoryHistory({ initialEntries: [initial] }),
    parseSearch,
    stringifySearch,
  });
  const Wrapper = queryWrapper();
  render(
    <ThemeProvider>
      <Wrapper>
        <RouterProvider router={router} />
      </Wrapper>
    </ThemeProvider>,
  );
  return router;
}
