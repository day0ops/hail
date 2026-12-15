import { PeekEnd } from "../components/BottomSheet";
import { formatCountdown, formatDistance, type LegProgress } from "./countdown";
import { DriverCard } from "./DriverCard";
import { firstName } from "./format";
import { Progress } from "./Progress";
import { Stops } from "./Stops";
import { TripActions } from "./TripActions";
import type { TripView } from "./types";

interface ArrivingPanelProps {
  trip: TripView;
  leg: LegProgress;
  onCancel: () => Promise<void>;
}

/** Driver on the way to the pickup: countdown, progress, stops, driver and actions. */
export function ArrivingPanel({ trip, leg, onCancel }: ArrivingPanelProps) {
  const driver = trip.driver;
  const name = driver ? firstName(driver.name) : "Your driver";
  const eta = leg.seconds === undefined ? undefined : formatCountdown(leg.seconds);
  return (
    <div className="stage">
      <p className="label">Driver arriving</p>
      <h1 className="headline" aria-live="polite" aria-atomic="true">
        {eta === undefined ? "Driver on the way" : leg.seconds! < 15 ? "Arriving now" : `Pickup in ${eta}`}
      </h1>
      <p className="subtle">
        {leg.meters === undefined ? `${name} is heading to you` : `${name} is ${formatDistance(leg.meters)} away`}
      </p>
      <Progress fraction={leg.fraction} label="Driver progress to pickup" />
      <PeekEnd />
      <Stops pickup={trip.pickup} dropoff={trip.dropoff} pickupMeta={eta ? `Pickup · ${eta}` : "Pickup"} />
      {driver && <DriverCard driver={driver} />}
      <TripActions onCancel={onCancel} />
    </div>
  );
}
