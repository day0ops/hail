import { PeekEnd } from "../components/BottomSheet";
import { DriverCard } from "./DriverCard";
import { Stops } from "./Stops";
import { TripActions } from "./TripActions";
import type { TripView } from "./types";

interface ArrivedPanelProps {
  trip: TripView;
  onCancel: () => Promise<void>;
}

/** The DriverArrived dwell: tell the rider which car to look for. */
export function ArrivedPanel({ trip, onCancel }: ArrivedPanelProps) {
  const driver = trip.driver;
  return (
    <div className="stage">
      <p className="label">Driver arrived</p>
      <h1 className="headline">Your driver is here</h1>
      <p className="subtle">
        {driver ? `Look for the ${driver.color.toLowerCase()} ${driver.car}, plate ${driver.plate}.` : "Head to your pickup point."}
      </p>
      <PeekEnd />
      <Stops pickup={trip.pickup} dropoff={trip.dropoff} pickupMeta="Pickup · Now" />
      {driver && <DriverCard driver={driver} />}
      <TripActions onCancel={onCancel} />
    </div>
  );
}
