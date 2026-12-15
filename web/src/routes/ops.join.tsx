import { createFileRoute } from "@tanstack/react-router";
import { RequireAuth } from "../auth/RequireAuth";
import { OpsJoinPage } from "../ops/OpsJoinPage";

export const Route = createFileRoute("/ops/join")({
  component: OpsJoinRoute,
});

// The root layout scopes /ops/* to the Keycloak session (AuthSurface), so a guest never signs in here.
function OpsJoinRoute() {
  return (
    <RequireAuth>
      <OpsJoinPage />
    </RequireAuth>
  );
}
