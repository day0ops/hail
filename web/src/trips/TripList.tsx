import { useInfiniteQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useCallback, useEffect, useRef, type RefObject } from "react";
import { useApi } from "../api/ApiScope";
import { fetchHistoryPage, type HistoryRide } from "../api/history";
import { useAuth } from "../auth/AuthProvider";
import { formatDuration, formatWhen, tripFare } from "./format";
import { StatusChips } from "./StatusChips";

/** Starts loading the next page this far before the end of the list scrolls into view. */
const PREFETCH_MARGIN = "480px";

/** Query key of one rider's history pages. */
const HISTORY_KEY = (userId: string) => ["history", userId, "rides"] as const;

/**
 * Calls onVisible whenever the sentinel is within the prefetch margin of the
 * scroller's bottom edge, while enabled. The scroller must be the root: with
 * the viewport as root, the margin would extend past the clipping scroller and do nothing.
 */
function useNearEnd(scroller: RefObject<HTMLElement | null>, enabled: boolean, onVisible: () => void) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = ref.current;
    if (!enabled || !el || !scroller.current) return;
    // Re-created after every page, so a sentinel that is still near keeps loading until the screen is full.
    const io = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) onVisible();
      },
      { root: scroller.current, rootMargin: `0px 0px ${PREFETCH_MARGIN}` },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [scroller, enabled, onVisible]);
  return ref;
}

function TripRow({ ride }: { ride: HistoryRide }) {
  const fare = tripFare(ride);
  const when = formatWhen(ride.requestedAt);
  return (
    <Link to="/trips/$tripId" params={{ tripId: ride.tripId }} state={{ fromList: true }} className="trip-row">
      <span className="trip-row__main">
        <span className="trip-row__place">{ride.dropoff.label}</span>
        <span className="trip-row__meta">{ride.status === "completed" ? `${when} · ${formatDuration(ride.durationSeconds)}` : when}</span>
      </span>
      <span className="trip-row__side">
        {fare.charged ? (
          <span className="trip-row__fare">{fare.amount}</span>
        ) : (
          <span className="trip-row__fare trip-row__fare--none">No charge</span>
        )}
        <StatusChips ride={ride} />
      </span>
    </Link>
  );
}

function ListSkeleton() {
  return (
    <div className="trip-list" role="status" aria-label="Loading your trips">
      {[0, 1, 2, 3].map((i) => (
        <div key={i} className="trip-row trip-row--skeleton">
          <span className="trip-row__main">
            <span className="skeleton__line" />
            <span className="skeleton__line skeleton__line--sm" />
          </span>
        </div>
      ))}
    </div>
  );
}

/**
 * The rider's past rides, newest first, as links to their detail pages. Pages
 * load from the history cursor as the end of the list nears the viewport.
 */
export function TripList() {
  const api = useApi();
  // RequireAuth guarantees a signed-in user whenever this renders.
  const { user } = useAuth();
  const query = useInfiniteQuery({
    queryKey: HISTORY_KEY(user!.id),
    queryFn: ({ pageParam, signal }) => fetchHistoryPage(api, pageParam, signal),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => last.nextCursor,
    // History grows as rides finish, so a revisit refetches behind the cached pages.
    staleTime: 0,
  });
  const { data, hasNextPage, isFetchingNextPage, isFetchNextPageError, fetchNextPage } = query;
  const onVisible = useCallback(() => void fetchNextPage(), [fetchNextPage]);
  const scroller = useRef<HTMLDivElement>(null);
  const sentinel = useNearEnd(scroller, hasNextPage && !isFetchingNextPage && !isFetchNextPageError, onVisible);
  const rides = data?.pages.flatMap((p) => p.rides) ?? [];

  let body;
  if (query.isPending) {
    body = <ListSkeleton />;
  } else if (query.isError && !data) {
    body = (
      <div className="trips__state">
        <h2 className="trips__state-title">We couldn't load your trips</h2>
        <p className="subtle">Check your connection and try again.</p>
        <div className="actions">
          <button type="button" className="btn btn--primary" onClick={() => void query.refetch()}>
            Try again
          </button>
        </div>
      </div>
    );
  } else if (rides.length === 0) {
    body = (
      <div className="trips__state">
        <h2 className="trips__state-title">No rides yet</h2>
        <p className="subtle">Rides you take show up here.</p>
        <div className="actions">
          <Link to="/ride" className="btn btn--primary">
            Book a ride
          </Link>
        </div>
      </div>
    );
  } else {
    body = (
      <>
        <ol className="trip-list" aria-label="Past rides">
          {rides.map((ride) => (
            <li key={ride.tripId}>
              <TripRow ride={ride} />
            </li>
          ))}
        </ol>
        <div className="trips__foot">
          {isFetchNextPageError ? (
            <div className="alert trips__more-error" role="alert">
              <span>We couldn't load more rides.</span>
              <button type="button" className="trips__retry" onClick={() => void fetchNextPage()}>
                Try again
              </button>
            </div>
          ) : isFetchingNextPage ? (
            <p className="hint trips__loading" role="status">
              <span className="conn__spinner" aria-hidden="true" />
              Loading more rides
            </p>
          ) : !hasNextPage ? (
            <p className="hint">That's all your rides</p>
          ) : null}
          {hasNextPage && <div ref={sentinel} className="trips__sentinel" aria-hidden="true" />}
        </div>
      </>
    );
  }

  return (
    <div className="trips" ref={scroller} data-scroll-restoration-id="trips">
      <div className="trips__inner">
        <header className="trips__head">
          <p className="label">Ride history</p>
          <h1 className="headline">Your trips</h1>
        </header>
        {body}
      </div>
    </div>
  );
}
