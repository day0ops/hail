import { createContext, useContext, useMemo, type ReactNode } from "react";
import { createApiFetch, type ApiFetch, type TokenProvider } from "./client";

const ApiContext = createContext<ApiFetch | null>(null);

/** Gives its subtree an ApiFetch bound to `token`; AuthProvider sets one per auth surface. */
export function ApiScope({ token, children }: { token: TokenProvider; children: ReactNode }) {
  const api = useMemo(() => createApiFetch(token), [token]);
  return <ApiContext.Provider value={api}>{children}</ApiContext.Provider>;
}

/** The ApiFetch for the current auth surface; throws outside an ApiScope. */
export function useApi(): ApiFetch {
  const api = useContext(ApiContext);
  if (!api) throw new Error("useApi must be used inside ApiScope");
  return api;
}
