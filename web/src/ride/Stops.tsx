import type { Place } from "./types";

interface StopsProps {
  pickup: Place;
  dropoff: Place;
  /** Secondary text under the pickup, e.g. "Pickup · 2 min". */
  pickupMeta?: string;
  dropoffMeta?: string;
}

/** Read-only pickup and drop-off pair, joined by a route rail. */
export function Stops({ pickup, dropoff, pickupMeta = "Pickup", dropoffMeta = "Drop-off" }: StopsProps) {
  return (
    <ol className="stops" aria-label="Route">
      <li className="stops__row">
        <span className="stops__dot" aria-hidden="true" />
        <span className="stops__text">
          <span className="stops__place">{pickup.label}</span>
          <span className="stops__meta">{pickupMeta}</span>
        </span>
      </li>
      <li className="stops__row">
        <span className="stops__square" aria-hidden="true" />
        <span className="stops__text">
          <span className="stops__place">{dropoff.label}</span>
          <span className="stops__meta">{dropoffMeta}</span>
        </span>
      </li>
    </ol>
  );
}
