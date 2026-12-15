import { PeekEnd } from "../components/BottomSheet";
import { formatCountdown, formatDistance, type LegProgress } from "./countdown";
import { DriverCard } from "./DriverCard";
import { Progress } from "./Progress";
import { Stops } from "./Stops";
import { TripActions } from "./TripActions";
import type { TripView } from "./types";

/** On the way to the drop-off: countdown, progress and the driver. */
export function InTripPanel({ trip, leg }: { trip: TripView; leg: LegProgress }) {
  const eta = leg.seconds === undefined ? undefined : formatCountdown(leg.seconds);
  return (
    <div className="stage">
      <p className="label">On your way</p>
      <h1 className="headline" aria-live="polite" aria-atomic="true">
        {eta === undefined ? "Enjoy your ride" : leg.seconds! < 15 ? "Arriving now" : `Arriving in ${eta}`}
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
