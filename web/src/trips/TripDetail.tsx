import { useQuery } from "@tanstack/react-query";
import { Link, useLocation, useRouter } from "@tanstack/react-router";
import { useState, type ReactNode } from "react";
import { ApiError } from "../api/client";
import { useApi } from "../api/ApiScope";
import { fetchHistoryRide, type HistoryRide } from "../api/history";
import { useAuth } from "../auth/AuthProvider";
import { BottomSheet, PeekEnd, type Snap } from "../components/BottomSheet";
import { PHONE_QUERY, useMediaQuery } from "../components/useMediaQuery";
import { usePanelLeft } from "../components/usePanelLeft";
import { MapView, type MapFit } from "../map/MapView";
import { PlaceOrigin, PlacePin } from "../map/PlacePin";
import { RouteLine } from "../map/RouteLine";
import { formatDistance } from "../ride/countdown";
import { DriverCard } from "../ride/DriverCard";
import { Stops } from "../ride/Stops";
import { routePoints, snapped, useRoute } from "../ride/useRoute";
import { ACCENT, useTheme } from "../theme/ThemeProvider";
import { formatDuration, formatTime, formatWhen, PAYMENT, tripFare } from "./format";
import { StatusChips } from "./StatusChips";

/** Query key of one ride in a rider's history. */
const RIDE_KEY = (userId: string, tripId: string) => ["history", userId, "ride", tripId] as const;

function summary(ride: HistoryRide): string {
  switch (ride.status) {
    case "completed":
      return `${formatDuration(ride.durationSeconds)} · ${formatDistance(ride.distanceMeters)}`;
    case "cancelled":
      return `Cancelled at ${formatTime(ride.endedAt)}`;
    case "no_driver":
      return "No driver was available";
  }
}

function BackIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M15 5l-7 7 7 7" />
    </svg>
  );
}

/**
 * Back to the trips list. Opened from the list, it goes back in history so the
 * list restores its scroll position and loaded pages; a deep link navigates to /trips.
 */
function BackToList() {
  const router = useRouter();
  const fromList = useLocation({ select: (l) => l.state.fromList === true });
  return (
    <Link
      to="/trips"
      className="icon-btn"
      aria-label="Back to trips"
      onClick={(e) => {
        if (!fromList) return;
        e.preventDefault();
        router.history.back();
      }}
    >
      <BackIcon />
    </Link>
  );
}

/** The detail panel's content for a loaded ride. */
function TripSummary({ ride }: { ride: HistoryRide }) {
  const completed = ride.status === "completed";
  const fare = tripFare(ride);
  const payment = PAYMENT[ride.paymentStatus];
  return (
    <div className="stage">
      <div className="stage__head">
        <BackToList />
        <StatusChips ride={ride} />
      </div>
      <p className="label trip__when">{formatWhen(ride.requestedAt)}</p>
      <h1 className="headline headline--sm">{ride.dropoff.label}</h1>
      <p className="subtle">{summary(ride)}</p>
      <PeekEnd />
      <Stops
        pickup={ride.pickup}
        dropoff={ride.dropoff}
        pickupMeta={completed ? `Picked up ${formatTime(ride.startedAt ?? ride.requestedAt)}` : "Pickup"}
        dropoffMeta={completed ? `Dropped off ${formatTime(ride.endedAt)}` : "Drop-off"}
      />
      {ride.driver && <DriverCard driver={ride.driver} />}
      <dl className="receipt">
        <div className="receipt__row">
          <dt>{fare.charged ? "Fare" : "Quoted fare"}</dt>
          <dd className={fare.charged ? "receipt__fare" : "receipt__fare receipt__fare--quoted"}>{fare.amount}</dd>
        </div>
        <div className="receipt__row">
          <dt>Pricing</dt>
          <dd>
            <span className="tag">{ride.pricingVersion}</span>
          </dd>
        </div>
        <div className="receipt__row">
          <dt>Payment</dt>
          <dd className={`payment payment--${payment.tone}`}>
            <span className="payment__dot" aria-hidden="true" />
            {payment.text}
          </dd>
        </div>
      </dl>
    </div>
  );
}

function DetailSkeleton() {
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

function NotFound() {
  return (
    <div className="stage">
      <p className="label">Trip</p>
      <h1 className="headline headline--sm">We couldn't find that ride</h1>
      <p className="subtle">It may have been removed, or the link is wrong.</p>
      <PeekEnd />
      <div className="actions">
        <Link to="/trips" className="btn btn--primary btn--block">
          Back to trips
        </Link>
      </div>
    </div>
  );
}

function LoadError({ onRetry }: { onRetry: () => void }) {
  return (
    <div className="stage">
      <p className="label">Trip</p>
      <h1 className="headline headline--sm">We couldn't load this ride</h1>
      <p className="subtle">Check your connection and try again.</p>
      <PeekEnd />
      <div className="actions">
        <Link to="/trips" className="btn btn--ghost">
          Back to trips
        </Link>
        <button type="button" className="btn btn--primary" onClick={onRetry}>
          Try again
        </button>
      </div>
    </div>
  );
}

/**
 * One past ride: its road route on the map, with places, times, distance,
 * driver, fare and payment in the floating panel (a bottom sheet on phones).
 * A ride without a drivable route shows its pins alone.
 */
export function TripDetail({ tripId }: { tripId: string }) {
  const { theme } = useTheme();
  const api = useApi();
  // RequireAuth guarantees a signed-in user whenever this renders.
  const { user } = useAuth();
  const query = useQuery({
    queryKey: RIDE_KEY(user!.id, tripId),
    queryFn: ({ signal }) => fetchHistoryRide(api, tripId, signal),
    // A pending payment settles after the ride ends, so a revisit refetches.
    staleTime: 0,
  });
  const ride = query.data;
  const route = useRoute(ride?.pickup, ride?.dropoff);
  const phone = useMediaQuery(PHONE_QUERY);
  const [panel, setPanel] = useState<HTMLElement | null>(null);
  const panelLeft = usePanelLeft(phone ? null : panel);
  const [sheetHeight, setSheetHeight] = useState(0);
  const [snap, setSnap] = useState<Snap>("half");
  const insets = phone ? { bottom: sheetHeight, left: 0 } : { bottom: 0, left: panelLeft };

  // Pins and the camera wait for the route to settle, so neither jumps when it arrives.
  const settled = ride && route.status !== "loading" ? ride : null;
  const fit: MapFit | null = settled && {
    key: `trip:${settled.tripId}:${route.status}`,
    points: routePoints(route, [settled.pickup, settled.dropoff]),
    maxZoom: 15,
  };
  const pins = settled && {
    pickup: snapped(settled.pickup, route, "start")!,
    dropoff: snapped(settled.dropoff, route, "end")!,
  };

  let body: ReactNode;
  if (ride) body = <TripSummary ride={ride} />;
  else if (query.error instanceof ApiError && query.error.status === 404) body = <NotFound />;
  else if (query.isError) body = <LoadError onRetry={() => void query.refetch()} />;
  else body = <DetailSkeleton />;

  return (
    <>
      <MapView padding={insets} fit={fit}>
          {route.status === "ready" && (
          <RouteLine geometry={route.route.geometry} accent={ACCENT[theme]} muted={ride?.status !== "completed"} />
        )}
        {settled && pins && (
          <>
            <PlaceOrigin position={settled.pickup} pin={pins.pickup} kind="pickup" />
            <PlaceOrigin position={settled.dropoff} pin={pins.dropoff} kind="dropoff" />
            <PlacePin position={pins.pickup} kind="pickup" />
            <PlacePin position={pins.dropoff} kind="dropoff" />
          </>
        )}
      </MapView>
      {phone ? (
        <BottomSheet label="Trip" snap={snap} onSnapChange={setSnap} onHeightChange={setSheetHeight}>
          <div className="panel__body">{body}</div>
        </BottomSheet>
      ) : (
        <section className="panel panel--scroll" aria-label="Trip" ref={setPanel}>
          <div className="panel__body">{body}</div>
        </section>
      )}
    </>
  );
}
