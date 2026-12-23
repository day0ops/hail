import { useState } from "react";
import { PeekEnd } from "../components/BottomSheet";
import { formatCountdown, formatDistance, type LegProgress } from "./countdown";
import { DriverCard } from "./DriverCard";
import { Progress } from "./Progress";
import { Stops } from "./Stops";
import { TripActions } from "./TripActions";
import type { TripView } from "./types";

/** On the way to the drop-off: countdown, progress and the driver. */
export function InTripPanel({ trip, leg }: { trip: TripView; leg: LegProgress }) {
  // Seconds goes undefined whenever the car's published speed reads 0 (a brief dwell), not just
  // before the first position arrives, so the last known value stands in rather than flickering.
  const [seconds, setSeconds] = useState(leg.seconds);
  if (leg.seconds !== undefined && leg.seconds !== seconds) setSeconds(leg.seconds);
  const eta = seconds === undefined ? undefined : formatCountdown(seconds);
  return (
    <div className="stage">
      <p className="label">On your way</p>
      <h1 className="headline" aria-live="polite" aria-atomic="true">
        {eta === undefined ? "Enjoy your ride" : seconds! < 15 ? "Arriving now" : `Arriving in ${eta}`}
      </h1>
      <p className="subtle">
        Heading to {trip.dropoff.label}
        {leg.meters !== undefined && ` · ${formatDistance(leg.meters)} left`}
      </p>
      <Progress fraction={leg.fraction} label="Trip progress" />
      <PeekEnd />
      <Stops pickup={trip.pickup} dropoff={trip.dropoff} pickupMeta="Picked up" dropoffMeta={eta ? `Drop-off · ${eta}` : "Drop-off"} />
      {trip.driver && <DriverCard driver={trip.driver} />}
      <TripActions />
    </div>
  );
}
