import { QueryClient } from "@tanstack/react-query";

/**
 * Builds the app's QueryClient for read paths (routes, place search, reverse
 * geocode). Failures surface at once instead of retrying, since every caller
 * shows its own error copy, and results stay fresh: a route or a place lookup
 * for the same input does not change while the app is open. Requests also run
 * while the browser reports offline: a local cluster is reachable without a
 * network, and a paused query would keep showing its last result as current.
 */
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        retry: false,
        staleTime: Infinity,
        refetchOnWindowFocus: false,
        refetchOnReconnect: false,
        networkMode: "always",
      },
      mutations: { networkMode: "always" },
    },
  });
}
