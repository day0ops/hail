import { createFileRoute } from "@tanstack/react-router";
import { lazy, Suspense } from "react";
import { RequireAuth } from "../auth/RequireAuth";
import { useAuth } from "../auth/AuthProvider";
import { MapView } from "../map/MapView";

// Fixture for /ride?demo=1 stays out of the main ride chunk.
const DemoOverlay = lazy(() => import("../map/demo"));

export const Route = createFileRoute("/ride")({
  // ?demo=1 draws a sample route and car; the only place the flag is read.
  validateSearch: (search: Record<string, unknown>): { demo?: true } => (search.demo === "1" ? { demo: true } : {}),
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
  const { demo } = Route.useSearch();
  return (
    <>
      <MapView>
        {demo && (
          <Suspense fallback={null}>
            <DemoOverlay />
          </Suspense>
        )}
      </MapView>
      <section className="panel" aria-label="Ride">
        <p className="label">Signed in</p>
        <h1 className="headline">{user?.name}</h1>
        <p className="subtle">Booking opens here once the live map is ready.</p>
      </section>
    </>
  );
}
