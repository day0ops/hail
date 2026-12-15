import { firstName, initials } from "./format";
import type { DriverProfile } from "./types";

/**
 * Driver avatar, first name and rating, car and plate, as riders check them at
 * pickup. Past rides carry no rating, so it is optional.
 */
export function DriverCard({ driver }: { driver: Omit<DriverProfile, "rating"> & { rating?: number } }) {
  return (
    <div className="driver">
      <span className="driver__avatar" aria-hidden="true">
        {initials(driver.name)}
      </span>
      <span className="driver__meta">
        <span className="driver__name">
          <span className="driver__first">{firstName(driver.name)}</span>
          {driver.rating !== undefined && (
            <span className="driver__rating" aria-label={`rated ${driver.rating.toFixed(1)} out of 5`}>
              <svg width="12" height="12" viewBox="0 0 24 24" aria-hidden="true">
                <path fill="currentColor" d="M12 2.5l2.9 6.1 6.6.8-4.9 4.6 1.3 6.6L12 17.3l-5.9 3.3 1.3-6.6-4.9-4.6 6.6-.8z" />
              </svg>
              {driver.rating.toFixed(1)}
            </span>
          )}
        </span>
        <span className="driver__car">
          {driver.color} {driver.car}
        </span>
      </span>
      <span className="plate" aria-label={`Plate ${driver.plate}`}>
        {driver.plate}
      </span>
    </div>
  );
}
