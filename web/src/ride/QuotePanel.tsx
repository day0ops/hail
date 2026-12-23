import { PeekEnd } from "../components/BottomSheet";
import { useCallback, useEffect, useRef, useState } from "react";
import { useApi } from "../api/ApiScope";
import { ApiError } from "../api/client";
import { formatCountdown, formatDistance, simulatedLegSeconds } from "./countdown";
import { formatFare } from "./format";
import { Stops } from "./Stops";
import type { Place, Quote, TripView } from "./types";

// Re-quote this long before expiry so a confirm never races the deadline.
const EXPIRY_MARGIN_MS = 5_000;
// Floor on the background refresh, so no timing bug can turn it into a request loop.
const MIN_REFRESH_MS = 10_000;

/**
 * A quote and its deadline on the monotonic clock, from its lifetime at
 * receipt. The server's absolute expiresAt is never compared with the local
 * wall clock, which can be minutes off.
 */
interface HeldQuote {
  quote: Quote;
  deadline: number;
}

function hold(quote: Quote): HeldQuote {
  return { quote, deadline: performance.now() + quote.expiresInSeconds * 1000 };
}

/** A random v4 UUID from crypto.getRandomValues, as trip-service expects a client-minted id. */
function newTripId(): string {
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6]! & 0x0f) | 0x40;
  b[8] = (b[8]! & 0x3f) | 0x80;
  const hex = [...b].map((x) => x.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

function msLeft(h: HeldQuote): number {
  return h.deadline - EXPIRY_MARGIN_MS - performance.now();
}

function expired(h: HeldQuote): boolean {
  // A malformed lifetime counts as expired, so Confirm re-quotes.
  return !(msLeft(h) > 0);
}

function refreshDelay(h: HeldQuote): number {
  const ms = msLeft(h);
  return Number.isFinite(ms) ? Math.max(MIN_REFRESH_MS, ms) : MIN_REFRESH_MS;
}

/** The quoted pickup wait in whole minutes, rounded up so it never promises too little. */
function pickupEta(seconds: number): string {
  return `${Math.max(1, Math.ceil(seconds / 60))} min`;
}

function quoteError(err: unknown): string {
  if (err instanceof ApiError && err.code === "outside_service_area") {
    return "Pickup and drop-off both need to be inside San Francisco.";
  }
  return "We couldn't get a price right now. Try again in a moment.";
}

function bookError(err: unknown): string {
  if (err instanceof ApiError && err.code === "quote_rider_mismatch") return "This price was issued to another rider.";
  return "We couldn't request your ride. Try again.";
}

interface QuotePanelProps {
  pickup: Place;
  dropoff: Place;
  /** Road distance of the previewed route, when known. */
  distanceMeters?: number;
  /** Called with the booked trip, or with the rider's current trip after a 409 ride_active. */
  onTrip: (trip: TripView) => void;
  onBack: () => void;
}

/**
 * Quote step: fare, trip time and pricing version, then Confirm. Quotes are
 * refreshed in the background before they expire. If Confirm finds the quote
 * expired (by its lifetime since receipt or the server's `expired_quote`), it
 * re-quotes: an unchanged fare is booked at once, a changed one is shown with
 * "Price updated from" and needs a second Confirm, so the booked fare is always
 * the one the rider saw. The trip id is minted once per panel, so a repeated
 * Confirm is idempotent.
 */
export function QuotePanel({ pickup, dropoff, distanceMeters, onTrip, onBack }: QuotePanelProps) {
  const api = useApi();
  const [held, setHeld] = useState<HeldQuote | null>(null);
  const quote = held?.quote ?? null;
  const [previousFare, setPreviousFare] = useState<number | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [bookingError, setBookingError] = useState<string | null>(null);
  const [booking, setBooking] = useState(false);
  const [tripId] = useState(newTripId);
  const [refreshFailures, setRefreshFailures] = useState(0);
  const quoteRef = useRef<HeldQuote | null>(null);
  const inFlight = useRef(false);

  const requote = useCallback(async (): Promise<Quote> => {
    const q = await api<Quote>("/api/trips/quotes", {
      method: "POST",
      body: JSON.stringify({ pickup, dropoff }),
    });
    const prev = quoteRef.current?.quote;
    // The note lasts only while the newest quote differs from the one before it.
    setPreviousFare(prev && prev.fareCents !== q.fareCents ? prev.fareCents : null);
    const h = hold(q);
    quoteRef.current = h;
    setHeld(h);
    setLoadError(null);
    // Drops a retry still pending from an earlier failure, which would replace this price early.
    setRefreshFailures(0);
    return q;
  }, [api, pickup, dropoff]);

  const load = useCallback(() => {
    requote().catch((err: unknown) => {
      console.warn("quote:", err);
      setLoadError(quoteError(err));
      // A background refresh (one after the first successful load) has no other path to
      // retry: the refresh timer below only re-arms on a new held quote, which this lacks.
      if (quoteRef.current) setRefreshFailures((n) => n + 1);
    });
  }, [requote]);

  useEffect(load, [load]);

  // Refresh just before expiry so the shown fare stays bookable.
  useEffect(() => {
    if (!held) return;
    const id = setTimeout(load, refreshDelay(held));
    return () => clearTimeout(id);
  }, [held, load]);

  // Retry a failed background refresh on its own; Confirm stays enabled meanwhile.
  useEffect(() => {
    if (refreshFailures === 0) return;
    const id = setTimeout(load, MIN_REFRESH_MS);
    return () => clearTimeout(id);
  }, [refreshFailures, load]);

  const book = (q: Quote) =>
    api<TripView>("/api/trips/rides", {
      method: "POST",
      body: JSON.stringify({ tripId, quoteToken: q.quoteToken }),
    });

  const confirm = async () => {
    const current = quoteRef.current;
    if (!current || inFlight.current) return;
    const seen = current.quote;
    inFlight.current = true;
    setBooking(true);
    setBookingError(null);
    // Confirming accepts the shown fare, so the "Price updated" note has done its job.
    setPreviousFare(null);
    // A fresh quote is bookable only at the fare the rider confirmed; otherwise
    // requote has surfaced the new price and the rider confirms again.
    const refreshed = async (): Promise<Quote | null> => {
      const q = await requote();
      return q.fareCents === seen.fareCents ? q : null;
    };
    try {
      let q = expired(current) ? await refreshed() : seen;
      if (!q) return;
      let trip: TripView;
      try {
        trip = await book(q);
      } catch (err) {
        // The server's clock decides; a quote it calls expired gets the same treatment.
        if (!(err instanceof ApiError && err.code === "expired_quote")) throw err;
        q = await refreshed();
        if (!q) return;
        trip = await book(q);
      }
      onTrip(trip);
    } catch (err) {
      const active = err instanceof ApiError && err.code === "ride_active" ? (err.body as { trip?: TripView })?.trip : undefined;
      if (active) {
        onTrip(active);
        return;
      }
      console.warn("book:", err);
      setBookingError(err instanceof ApiError && err.code === "ride_active" ? "You already have a ride in progress." : bookError(err));
    } finally {
      inFlight.current = false;
      setBooking(false);
    }
  };

  const tripSeconds = distanceMeters ? simulatedLegSeconds(distanceMeters, "trip") : undefined;

  return (
    <div className="stage">
      <div className="stage__head">
        <p className="label">Your ride</p>
        {quote && <span className="tag" title="Pricing service version that priced this ride">Pricing {quote.pricingVersion}</span>}
      </div>
      {quote ? (
        <>
          <p className="headline" aria-live="polite">
            {formatFare(quote.fareCents, quote.currency)}
          </p>
          <p className="subtle">
            {[
              quote.pickupEtaSeconds ? `Driver ${pickupEta(quote.pickupEtaSeconds)} away` : null,
              distanceMeters ? formatDistance(distanceMeters) : null,
              tripSeconds ? `about ${formatCountdown(tripSeconds)} trip` : null,
            ]
              .filter(Boolean)
              .join(" · ") || "Fare locked in when you confirm"}
          </p>
          {previousFare !== null && (
            <p className="note" role="status">
              Price updated from {formatFare(previousFare, quote.currency)}.
            </p>
          )}
        </>
      ) : loadError ? (
        <p className="headline headline--sm">No price yet</p>
      ) : (
        <div className="skeleton" aria-label="Getting your price" role="status">
          <span className="skeleton__line skeleton__line--lg" />
          <span className="skeleton__line" />
        </div>
      )}
      <PeekEnd />

      <Stops pickup={pickup} dropoff={dropoff} />

      {loadError && (
        <p className="alert" role="alert">
          {loadError}
        </p>
      )}
      {bookingError && (
        <p className="alert" role="alert">
          {bookingError}
        </p>
      )}

      <div className="actions">
        <button type="button" className="btn btn--ghost" onClick={onBack}>
          Back
        </button>
        {loadError && !quote ? (
          <button type="button" className="btn btn--primary" onClick={load}>
            Try again
          </button>
        ) : (
          <button
            type="button"
            className="btn btn--primary"
            onClick={() => void confirm()}
            disabled={!quote || booking}
            aria-busy={booking}
          >
            {booking ? "Requesting" : "Confirm ride"}
          </button>
        )}
      </div>
    </div>
  );
}
