import { PeekEnd } from "../components/BottomSheet";
import { useId, useState } from "react";
import { formatCountdown } from "./countdown";
import { firstName, formatFare } from "./format";
import type { PaymentStatus, TripView } from "./types";

const PAYMENT: Record<PaymentStatus, { text: string; tone: string }> = {
  pending: { text: "Processing payment", tone: "pending" },
  captured: { text: "Paid", tone: "ok" },
  failed: { text: "Payment failed", tone: "failed" },
};

function rideSeconds(trip: TripView): number | undefined {
  if (!trip.startedAt || !trip.endedAt) return undefined;
  return Math.max(0, (Date.parse(trip.endedAt) - Date.parse(trip.startedAt)) / 1000);
}

/** Five-star rating; cosmetic, nothing is sent. Native radios give arrow-key support. */
function Rating({ name }: { name: string }) {
  const group = useId();
  const [stars, setStars] = useState(0);
  return (
    <fieldset className="rating">
      <legend className="rating__legend">{stars ? `Thanks for rating ${name}` : `Rate ${name}`}</legend>
      <div className="rating__stars">
        {[1, 2, 3, 4, 5].map((n) => (
          <label key={n} className={`rating__star${n <= stars ? " rating__star--on" : ""}`}>
            <input type="radio" name={group} value={n} checked={stars === n} onChange={() => setStars(n)} className="sr-only" />
            <span className="sr-only">{n === 1 ? "1 star" : `${n} stars`}</span>
            <svg width="26" height="26" viewBox="0 0 24 24" aria-hidden="true">
              <path d="M12 2.5l2.9 6.1 6.6.8-4.9 4.6 1.3 6.6L12 17.3l-5.9 3.3 1.3-6.6-4.9-4.6 6.6-.8z" />
            </svg>
          </label>
        ))}
      </div>
    </fieldset>
  );
}

/** Trip done: fare, payment status, a cosmetic rating and Book again. */
export function CompletedPanel({ trip, onBookAgain }: { trip: TripView; onBookAgain: () => void }) {
  const payment = PAYMENT[trip.paymentStatus ?? "pending"];
  const seconds = rideSeconds(trip);
  return (
    <div className="stage">
      <p className="label">Trip complete</p>
      <h1 className="headline">You've arrived</h1>
      <p className="subtle">
        {trip.dropoff.label}
        {seconds !== undefined && ` · ${formatCountdown(seconds)} ride`}
      </p>
      <dl className="receipt">
        <div className="receipt__row">
          <dt>Fare</dt>
          <dd className="receipt__fare">{formatFare(trip.fareCents, trip.currency)}</dd>
        </div>
        <div className="receipt__row">
          <dt>Pricing</dt>
          <dd>
            <span className="tag">{trip.pricingVersion}</span>
          </dd>
        </div>
        <div className="receipt__row">
          <dt>Payment</dt>
          <dd className={`payment payment--${payment.tone}`} role="status">
            <span className="payment__dot" aria-hidden="true" />
            {payment.text}
          </dd>
        </div>
      </dl>
      <PeekEnd />
      {trip.driver && <Rating name={firstName(trip.driver.name)} />}
      <div className="actions">
        <button type="button" className="btn btn--primary btn--block" onClick={onBookAgain}>
          Book again
        </button>
      </div>
    </div>
  );
}

/** The ride was cancelled before pickup. */
export function CancelledPanel({ onBook }: { onBook: () => void }) {
  return (
    <div className="stage">
      <p className="label">Ride cancelled</p>
      <h1 className="headline">Your ride was cancelled</h1>
      <p className="subtle">You haven't been charged for this ride.</p>
      <PeekEnd />
      <div className="actions">
        <button type="button" className="btn btn--primary btn--block" onClick={onBook} autoFocus>
          Book a ride
        </button>
      </div>
    </div>
  );
}
