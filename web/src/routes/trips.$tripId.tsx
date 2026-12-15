import { createFileRoute } from "@tanstack/react-router";
import { RequireAuth } from "../auth/RequireAuth";
import { TripDetail } from "../trips/TripDetail";

export const Route = createFileRoute("/trips/$tripId")({
  component: TripRoute,
});

function TripRoute() {
  const { tripId } = Route.useParams();
  return (
    <RequireAuth>
      <TripDetail key={tripId} tripId={tripId} />
    </RequireAuth>
  );
}
