import { createRouter, RouterProvider } from "@tanstack/react-router";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { routeTree } from "./routeTree.gen";
import { parseSearch, stringifySearch } from "./searchParams";
import "./styles.css";

// Restores the trips list (data-scroll-restoration-id) when coming back from a ride.
const router = createRouter({ routeTree, scrollRestoration: true, parseSearch, stringifySearch });

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}

declare module "@tanstack/history" {
  interface HistoryState {
    /** Set on a trip opened from the trips list, so its back control can return to the list's scroll position. */
    fromList?: boolean;
  }
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <RouterProvider router={router} />
  </StrictMode>,
);
