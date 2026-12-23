import { createFileRoute } from "@tanstack/react-router";
import { RequireAuth } from "../auth/RequireAuth";
import { ConsolePage } from "../console/ConsolePage";

export const Route = createFileRoute("/ops/")({
  component: OpsConsoleRoute,
});

// The root layout scopes /ops/* to the Keycloak session (AuthSurface), so a guest never signs in here.
function OpsConsoleRoute() {
  return (
    <RequireAuth>
      <ConsolePage />
    </RequireAuth>
  );
}
