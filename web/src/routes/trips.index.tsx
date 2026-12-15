import { createFileRoute } from "@tanstack/react-router";
import { RequireAuth } from "../auth/RequireAuth";
import { TripList } from "../trips/TripList";

export const Route = createFileRoute("/trips/")({
  component: TripsRoute,
});

function TripsRoute() {
  return (
    <RequireAuth>
      <TripList />
    </RequireAuth>
  );
}
