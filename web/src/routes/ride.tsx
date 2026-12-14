import { createFileRoute } from "@tanstack/react-router";
import { RequireAuth } from "../auth/RequireAuth";
import { useAuth } from "../auth/AuthProvider";

export const Route = createFileRoute("/ride")({
  component: RideRoute,
});

function RideRoute() {
  return (
    <RequireAuth>
      <Ride />
    </RequireAuth>
  );
}

function Ride() {
  const { user } = useAuth();
  return (
    <section className="panel" aria-label="Ride">
      <p className="label">Signed in</p>
      <h1 className="headline">{user?.name}</h1>
      <p className="subtle">Booking opens here once the live map is ready.</p>
    </section>
  );
}
