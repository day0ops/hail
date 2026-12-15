import type { HistoryRide } from "../api/history";
import { STATUS } from "./format";

/**
 * How a past ride ended. A failed charge replaces the Completed chip, since only
 * completed rides are charged and one chip keeps narrow rows from truncating.
 */
export function StatusChips({ ride }: { ride: Pick<HistoryRide, "status" | "paymentStatus"> }) {
  if (ride.paymentStatus === "failed") return <span className="chip chip--failed">Payment failed</span>;
  const status = STATUS[ride.status];
  return <span className={`chip chip--${status.tone}`}>{status.text}</span>;
}
