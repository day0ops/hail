import { QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { ApiScope } from "../api/ApiScope";
import { createQueryClient } from "../api/query";

const testToken = () => Promise.resolve("tok");

/** A render wrapper with a fresh QueryClient, so no cached result leaks between tests, and an ApiScope whose token is "tok". */
export function queryWrapper() {
  const client = createQueryClient();
  return function QueryWrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <ApiScope token={testToken}>{children}</ApiScope>
      </QueryClientProvider>
    );
  };
}
