import { PeekEnd } from "../components/BottomSheet";
import { useEffect, useState } from "react";
import { formatFare } from "./format";
import { Stops } from "./Stops";
import { TripActions } from "./TripActions";
import type { TripView } from "./types";

/** How long matching runs before the copy changes to "Still searching". */
export const STILL_SEARCHING_MS = 10_000;

interface MatchingPanelProps {
  trip: TripView;
  onCancel: () => Promise<void>;
}

/** Searching for a driver; after 10 s it reassures the rider it is still looking. */
export function MatchingPanel({ trip, onCancel }: MatchingPanelProps) {
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    const requested = trip.requestedAt ? Date.parse(trip.requestedAt) : Date.now();
    const id = setTimeout(() => setSlow(true), Math.max(0, requested + STILL_SEARCHING_MS - Date.now()));
    return () => clearTimeout(id);
  }, [trip.requestedAt]);

  return (
    <div className="stage">
      <div className="stage__head">
        <p className="label">Matching</p>
        <span className="tag">{formatFare(trip.fareCents, trip.currency)}</span>
      </div>
      <h1 className="headline" aria-live="polite">
        {slow ? "Still searching" : "Finding your driver"}
      </h1>
      <p className="subtle" aria-live="polite">
        {slow ? "It's busy nearby. We'll keep looking for the closest driver." : "This usually takes a few seconds."}
      </p>
      <div className="scan" aria-hidden="true">
        <span className="scan__bar" />
      </div>
      <PeekEnd />
      <Stops pickup={trip.pickup} dropoff={trip.dropoff} />
      <TripActions onCancel={onCancel} />
    </div>
  );
}

interface NoDriverPanelProps {
  trip: TripView;
  onRetry: () => void;
  onChangeRoute: () => void;
}

/** Dispatch gave up: offer a new ride on the same route. */
export function NoDriverPanel({ trip, onRetry, onChangeRoute }: NoDriverPanelProps) {
  return (
    <div className="stage">
      <p className="label">No driver found</p>
      <h1 className="headline">No drivers available</h1>
      <p className="subtle">Every nearby driver is busy right now. You haven't been charged.</p>
      <PeekEnd />
      <Stops pickup={trip.pickup} dropoff={trip.dropoff} />
      <div className="actions">
        <button type="button" className="btn btn--ghost" onClick={onChangeRoute}>
          Change route
        </button>
        <button type="button" className="btn btn--primary" onClick={onRetry} autoFocus>
          Try again
        </button>
      </div>
    </div>
  );
}
