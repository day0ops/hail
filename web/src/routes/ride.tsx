import { isCancelledError, useQueryClient } from "@tanstack/react-query";
import { createFileRoute } from "@tanstack/react-router";
import type { LineString } from "geojson";
import type { LngLat as MapLngLat } from "maplibre-gl";
import { useCallback, useEffect, useState, type ReactNode } from "react";
import { ApiError, apiFetch } from "../api/client";
import { useAuth } from "../auth/AuthProvider";
import { RequireAuth } from "../auth/RequireAuth";
import { BottomSheet, PeekEnd, type Snap } from "../components/BottomSheet";
import { useMediaQuery } from "../components/useMediaQuery";
import { CarMarker } from "../map/CarMarker";
import type { LngLat } from "../map/interpolate";
import { KeepInView } from "../map/KeepInView";
import { MapView, type MapFit } from "../map/MapView";
import { PlaceOrigin, PlacePin } from "../map/PlacePin";
import { RouteLine } from "../map/RouteLine";
import { ArrivedPanel } from "../ride/ArrivedPanel";
import { ArrivingPanel } from "../ride/ArrivingPanel";
import { CancelledPanel, CompletedPanel } from "../ride/CompletedPanel";
import { formatCountdown, legProgress, remainingLine, type LegProgress } from "../ride/countdown";
import { InTripPanel } from "../ride/InTripPanel";
import { deriveStage, type LocalState, type Stage } from "../ride/machine";
import { MatchingPanel, NoDriverPanel } from "../ride/MatchingPanel";
import { PlanPanel, type PlanField, type Preview } from "../ride/PlanPanel";
import { QuotePanel } from "../ride/QuotePanel";
import { isTerminal, type DriverPosition, type Place, type PlaceResult, type TripView } from "../ride/types";
import { useRiderStream } from "../ride/useRiderStream";
import { useRoute, type RouteState } from "../ride/useRoute";
import { ACCENT, useTheme } from "../theme/ThemeProvider";

export const Route = createFileRoute("/ride")({
  component: RideRoute,
});

/** Default pickup: a central, well-known spot, since the app never asks for geolocation. */
const UNION_SQUARE: Place = { lat: 37.78794, lng: -122.407549, label: "Union Square" };

// Matches the bottom sheet breakpoint in styles.css.
const PHONE_QUERY = "(max-width: 767px)";

type SheetStage = Stage | "loading";

/**
 * Where the phone sheet rests when a stage begins. Planning and the finished
 * ride need their actions; the live ride keeps the map in view with a compact summary.
 */
const DEFAULT_SNAP: Record<SheetStage, Snap> = {
  loading: "half",
  plan: "half",
  quote: "half",
  matching: "half",
  noDriver: "half",
  arriving: "peek",
  arrived: "peek",
  inTrip: "peek",
  completed: "half",
  cancelled: "half",
};

type Pick = { status: "idle" } | { status: "loading" } | { status: "error"; message: string };

function RideRoute() {
  return (
    <RequireAuth>
      <Ride />
    </RequireAuth>
  );
}

function pickError(err: unknown): string {
  if (err instanceof ApiError && err.code === "outside_service_area") {
    return "That spot is outside our San Francisco service area.";
  }
  if (err instanceof ApiError && err.status === 404) return "No street there. Try a spot closer to a road.";
  return "We couldn't look up that spot. Try again.";
}

/** Right edge of the floating desktop panel, which the map keeps clear of. */
function usePanelLeft(panel: HTMLElement | null): number {
  const [left, setLeft] = useState(0);
  useEffect(() => {
    if (!panel) return;
    const measure = () => setLeft(Math.round(panel.offsetLeft + panel.offsetWidth));
    const ro = new ResizeObserver(measure);
    ro.observe(panel);
    measure();
    return () => ro.disconnect();
  }, [panel]);
  return left;
}

function routePoints(route: RouteState, fallback: (Place | null | undefined)[]): LngLat[] {
  if (route.status === "ready") return route.route.geometry.coordinates.map(([lng, lat]) => ({ lng: lng!, lat: lat! }));
  return fallback.filter((p): p is Place => !!p);
}

const LIVE_STAGES: ReadonlySet<Stage> = new Set(["matching", "arriving", "arrived", "inTrip", "completed", "noDriver", "cancelled"]);

function Ride() {
  const { theme } = useTheme();
  const accent = ACCENT[theme];
  const { renewing } = useAuth();
  const { view, status, applyTrip } = useRiderStream();
  const [local, setLocal] = useState<LocalState>({ draft: "plan" });
  const [pickup, setPickup] = useState<Place | null>(UNION_SQUARE);
  const [dropoff, setDropoff] = useState<Place | null>(null);
  const [target, setTarget] = useState<PlanField>("dropoff");
  const [pick, setPick] = useState<Pick>({ status: "idle" });
  const [followEpoch, setFollowEpoch] = useState(0);
  const [approachFrom, setApproachFrom] = useState<{ tripId: string; at: LngLat } | null>(null);
  const phone = useMediaQuery(PHONE_QUERY);
  const [panel, setPanel] = useState<HTMLElement | null>(null);
  const panelLeft = usePanelLeft(phone ? null : panel);
  const [sheetHeight, setSheetHeight] = useState(0);
  const insets = phone ? { bottom: sheetHeight, left: 0 } : { bottom: 0, left: panelLeft };
  const queryClient = useQueryClient();

  const trip = view?.trip ?? null;
  const driver = view?.driver;

  // A live trip seen on the stream (a reload, another tab) is followed to its end.
  if (trip && !isTerminal(trip.state) && local.followedTripId !== trip.id) {
    setLocal((l) => ({ ...l, followedTripId: trip.id }));
  }

  const stage = deriveStage(view, local);
  const liveTrip = LIVE_STAGES.has(stage) ? trip : null;

  // The approach route starts where the driver was first seen on this trip.
  if (stage === "arriving" && trip && driver && approachFrom?.tripId !== trip.id) {
    setApproachFrom({ tripId: trip.id, at: { lng: driver.lng, lat: driver.lat } });
  }

  const route = useRoute(liveTrip ? liveTrip.pickup : pickup, liveTrip ? liveTrip.dropoff : dropoff);
  const approach = useRoute(
    stage === "arriving" && approachFrom?.tripId === trip?.id ? approachFrom?.at : null,
    stage === "arriving" ? trip?.pickup : null,
  );

  const leg: LegProgress =
    stage === "arriving" && trip
      ? legProgress(driver, trip.pickup, approach.status === "ready" ? approach.route.geometry.coordinates : null, "pickup")
      : stage === "inTrip" && trip
        ? legProgress(driver, trip.dropoff, route.status === "ready" ? route.route.geometry.coordinates : null, "trip")
        : { fraction: 0 };

  const setPlace = useCallback((field: PlanField, place: Place) => {
    setPick({ status: "idle" });
    if (field === "pickup") {
      setPickup(place);
      setTarget("dropoff");
    } else {
      setDropoff(place);
    }
  }, []);

  const onMapClick = useCallback(
    (ll: MapLngLat) => {
      if (stage !== "plan") return;
      const field = target;
      const lat = ll.lat.toFixed(6);
      const lng = ll.lng.toFixed(6);
      setPick({ status: "loading" });
      // A newer pick supersedes any lookup still in flight.
      void queryClient.cancelQueries({ queryKey: ["places", "reverse"] });
      queryClient
        .fetchQuery({
          queryKey: ["places", "reverse", { lat, lng }],
          queryFn: ({ signal }) => apiFetch<PlaceResult>(`/api/places/reverse?lat=${lat}&lng=${lng}`, { signal }),
        })
        .then(
          (r) => setPlace(field, { lat: r.lat, lng: r.lng, label: r.label }),
          (err: unknown) => {
            if (isCancelledError(err)) return;
            console.warn("reverse geocode:", err);
            setPick({ status: "error", message: pickError(err) });
          },
        );
    },
    [stage, target, setPlace, queryClient],
  );

  const follow = useCallback((t: TripView) => {
    applyTrip(t);
    setLocal((l) => ({ ...l, draft: "plan", followedTripId: t.id }));
  }, [applyTrip]);

  const dismiss = (t: TripView, next: { draft: LocalState["draft"]; pickup: Place | null; dropoff: Place | null }) => {
    setPickup(next.pickup);
    setDropoff(next.dropoff);
    setTarget("dropoff");
    setPick({ status: "idle" });
    setLocal({ draft: next.draft, followedTripId: t.id, dismissedTripId: t.id });
  };

  const tripId = trip?.id;
  const cancel = useCallback(async () => {
    if (!tripId) return;
    try {
      applyTrip(await apiFetch<TripView>(`/api/trips/rides/${encodeURIComponent(tripId)}/cancel`, { method: "POST" }));
    } catch (err) {
      console.warn("cancel:", err);
      const current = err instanceof ApiError ? (err.body as { trip?: TripView } | undefined)?.trip : undefined;
      if (current) {
        applyTrip(current);
        if (current.state === "InProgress") {
          throw new Error("Your trip has already started, so it can't be cancelled.", { cause: err });
        }
        // Any other state (already cancelled, completed) speaks for itself once applied.
        return;
      }
      throw new Error("We couldn't cancel your ride. Try again.", { cause: err });
    }
  }, [tripId, applyTrip]);

  const preview: Preview = route.status === "ready" ? { status: "ready", distanceMeters: route.route.distanceMeters } : route;

  const fit = frame(stage, { pickup, dropoff, trip, driver, route, approach, followEpoch });
  const eta = leg.seconds === undefined ? undefined : formatCountdown(leg.seconds);
  const showCar = (stage === "arriving" || stage === "arrived" || stage === "inTrip") && driver;
  const legRoute = stage === "arriving" ? approach : route;
  const lineGeometry: LineString | null =
    legRoute.status !== "ready"
      ? null
      : (stage === "arriving" || stage === "inTrip") && driver
        ? { type: "LineString", coordinates: remainingLine(legRoute.route.geometry.coordinates, driver) }
        : legRoute.route.geometry;
  const places = {
    pickup: liveTrip ? liveTrip.pickup : pickup,
    dropoff: liveTrip ? liveTrip.dropoff : dropoff,
  };
  // Pins sit where the drawn route meets the road; the approach route owns the pickup while arriving.
  const approachReady = stage === "arriving" && approach.status === "ready";
  const pins = {
    pickup: approachReady ? snapped(places.pickup, approach, "end") : snapped(places.pickup, route, "start"),
    dropoff: snapped(places.dropoff, route, "end"),
  };

  // A chip spans past its pin, so the origin dot hides while the chip shows rather than sit under it.
  const chips = {
    pickup: stage === "arriving" && eta ? `Pickup · ${eta}` : stage === "arrived" ? "Driver is here" : undefined,
    dropoff: stage === "inTrip" && eta ? `Drop-off · ${eta}` : undefined,
  };

  // Until a snapshot arrives the rider may have a live trip, so never offer Plan.
  const loading = view === null && status !== "live";
  const sheetStage: SheetStage = loading ? "loading" : stage;
  const [sheet, setSheet] = useState<{ stage: SheetStage; snap: Snap }>({ stage: sheetStage, snap: DEFAULT_SNAP[sheetStage] });
  if (sheet.stage !== sheetStage) setSheet({ stage: sheetStage, snap: DEFAULT_SNAP[sheetStage] });
  const setSnap = useCallback((snap: Snap) => setSheet((cur) => ({ ...cur, snap })), []);
  let body: ReactNode;
  if (loading) {
    body = status === "unavailable" ? <StreamUnavailable /> : <PanelSkeleton />;
  } else if (stage === "plan") {
    body = (
      <PlanPanel
        pickup={pickup}
        dropoff={dropoff}
        onChange={setPlace}
        onSwap={() => {
          setPickup(dropoff);
          setDropoff(pickup);
        }}
        target={target}
        onTarget={setTarget}
        preview={preview}
        pick={pick}
        near={pickup ?? undefined}
        onContinue={() => setLocal((l) => ({ ...l, draft: "quote" }))}
      />
    );
  } else if (stage === "quote" && pickup && dropoff) {
    body = (
      <QuotePanel
        pickup={pickup}
        dropoff={dropoff}
        distanceMeters={route.status === "ready" ? route.route.distanceMeters : undefined}
        onTrip={follow}
        onBack={() => setLocal((l) => ({ ...l, draft: "plan" }))}
      />
    );
  } else if (trip && stage === "matching") {
    body = <MatchingPanel trip={trip} onCancel={cancel} />;
  } else if (trip && stage === "noDriver") {
    body = (
      <NoDriverPanel
        trip={trip}
        onRetry={() => dismiss(trip, { draft: "quote", pickup: trip.pickup, dropoff: trip.dropoff })}
        onChangeRoute={() => dismiss(trip, { draft: "plan", pickup: trip.pickup, dropoff: trip.dropoff })}
      />
    );
  } else if (trip && stage === "arriving") {
    body = <ArrivingPanel trip={trip} leg={leg} onCancel={cancel} />;
  } else if (trip && stage === "arrived") {
    body = <ArrivedPanel trip={trip} onCancel={cancel} />;
  } else if (trip && stage === "inTrip") {
    body = <InTripPanel trip={trip} leg={leg} />;
  } else if (trip && stage === "completed") {
    body = <CompletedPanel trip={trip} onBookAgain={() => dismiss(trip, { draft: "plan", pickup: trip.dropoff, dropoff: null })} />;
  } else if (trip && stage === "cancelled") {
    body = <CancelledPanel onBook={() => dismiss(trip, { draft: "plan", pickup: trip.pickup, dropoff: trip.dropoff })} />;
  }

  return (
    <>
      <MapView padding={insets} fit={fit} onMapClick={onMapClick}>
        {lineGeometry && <RouteLine geometry={lineGeometry} accent={accent} />}
        {places.pickup && pins.pickup && stage !== "inTrip" && !chips.pickup && (
          <PlaceOrigin position={places.pickup} pin={pins.pickup} kind="pickup" />
        )}
        {places.dropoff && pins.dropoff && !chips.dropoff && (
          <PlaceOrigin position={places.dropoff} pin={pins.dropoff} kind="dropoff" />
        )}
        {pins.pickup && stage !== "inTrip" && (
          <PlacePin position={pins.pickup} kind="pickup" searching={stage === "matching"} chip={chips.pickup} />
        )}
        {pins.dropoff && <PlacePin position={pins.dropoff} kind="dropoff" chip={chips.dropoff} />}
        {showCar && (
          <>
            <CarMarker
              position={{ lng: driver.lng, lat: driver.lat }}
              heading={driver.heading}
              status={driver.status}
              accent={accent}
            />
            {stage !== "arrived" && <KeepInView position={driver} onLeave={() => setFollowEpoch((e) => e + 1)} />}
          </>
        )}
      </MapView>
      {(status === "reconnecting" || status === "unavailable") && (
        <div className="conn" role="status">
          <span className="conn__spinner" aria-hidden="true" />
          {renewing ? "Renewing your session" : "Reconnecting to live updates"}
        </div>
      )}
      {phone ? (
        <BottomSheet label="Ride" snap={sheet.snap} onSnapChange={setSnap} onHeightChange={setSheetHeight}>
          <div className="panel__body" key={sheetStage}>
            {body}
          </div>
        </BottomSheet>
      ) : (
        <section className="panel" aria-label="Ride" ref={setPanel}>
          <div className="panel__body" key={sheetStage}>
            {body}
          </div>
        </section>
      )}
    </>
  );
}

/** The route's snapped endpoint for a place, or the place itself until the route is ready. */
function snapped(place: Place | null, route: RouteState, end: "start" | "end"): LngLat | null {
  if (!place) return null;
  const coords = route.status === "ready" ? route.route.geometry.coordinates : [];
  const c = end === "start" ? coords[0] : coords[coords.length - 1];
  return c ? { lng: c[0]!, lat: c[1]! } : place;
}

function PanelSkeleton() {
  return (
    <div className="stage" role="status" aria-label="Loading your ride">
      <div className="skeleton">
        <span className="skeleton__line skeleton__line--sm" />
        <span className="skeleton__line skeleton__line--lg" />
        <span className="skeleton__line" />
      </div>
    </div>
  );
}

/** The stream has never delivered a snapshot; it keeps retrying behind this. */
function StreamUnavailable() {
  return (
    <div className="stage" role="status">
      <p className="label">Live updates</p>
      <h1 className="headline">Live updates are unavailable</h1>
      <p className="subtle">We'll keep trying to reconnect. This page updates on its own once we're back.</p>
      <PeekEnd />
    </div>
  );
}

interface FrameInput {
  pickup: Place | null;
  dropoff: Place | null;
  trip: TripView | null;
  driver?: DriverPosition;
  route: RouteState;
  approach: RouteState;
  followEpoch: number;
}

/** What the camera frames in each stage, keyed so it moves only when the framing should change. */
function frame(stage: Stage, { pickup, dropoff, trip, driver, route, approach, followEpoch }: FrameInput): MapFit | null {
  const ready = route.status === "ready";
  switch (stage) {
    case "plan":
    case "quote": {
      if (!pickup && !dropoff) return null;
      const key = `plan:${pickup?.lng},${pickup?.lat}:${dropoff?.lng},${dropoff?.lat}:${ready}`;
      return { key, points: routePoints(pickup && dropoff ? route : { status: "idle" }, [pickup, dropoff]), maxZoom: 15 };
    }
    case "arriving": {
      if (!trip) return null;
      const points = [...routePoints(approach, [trip.pickup]), ...(driver ? [driver] : [])];
      return { key: `arriving:${trip.id}:${!!driver}:${approach.status}:${followEpoch}`, points, maxZoom: 16 };
    }
    case "arrived":
      if (!trip) return null;
      return { key: `arrived:${trip.id}`, points: [trip.pickup, ...(driver ? [driver] : [])], maxZoom: 16.5 };
    case "inTrip": {
      if (!trip) return null;
      const points = [...routePoints(route, [trip.pickup, trip.dropoff]), ...(driver ? [driver] : [])];
      return { key: `inTrip:${trip.id}:${ready}:${followEpoch}`, points, maxZoom: 16 };
    }
    default:
      if (!trip) return null;
      return { key: `${stage}:${trip.id}:${ready}`, points: routePoints(route, [trip.pickup, trip.dropoff]), maxZoom: 15 };
  }
}
