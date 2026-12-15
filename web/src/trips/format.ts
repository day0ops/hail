import type { HistoryPaymentStatus, HistoryRide, HistoryStatus } from "../api/history";
import { formatFare } from "../ride/format";

/** Locale and time zone overrides; both default to the rider's browser settings. */
export interface ClockOptions {
  locale?: string;
  timeZone?: string;
}

/** "6:42 PM" in the rider's locale and time zone. */
export function formatTime(iso: string, { locale, timeZone }: ClockOptions = {}): string {
  return new Intl.DateTimeFormat(locale, { hour: "numeric", minute: "2-digit", timeZone }).format(new Date(iso));
}

/** "Mon, Dec 8 · 6:42 PM" in the rider's locale and time zone. */
export function formatWhen(iso: string, opts: ClockOptions = {}): string {
  const date = new Intl.DateTimeFormat(opts.locale, {
    weekday: "short",
    month: "short",
    day: "numeric",
    timeZone: opts.timeZone,
  }).format(new Date(iso));
  return `${date} · ${formatTime(iso, opts)}`;
}

/** "14 min" under an hour, then "1 h 05 min"; "<1 min" for a ride shorter than half a minute. */
export function formatDuration(seconds: number): string {
  const minutes = Math.round(Math.max(0, seconds) / 60);
  if (minutes < 1) return "<1 min";
  if (minutes < 60) return `${minutes} min`;
  return `${Math.floor(minutes / 60)} h ${String(minutes % 60).padStart(2, "0")} min`;
}

/**
 * A ride's fare for display. Cancelled and no-driver rides still carry their
 * quoted fare, so charged is false for them and callers must not show it as paid.
 */
export function tripFare(ride: Pick<HistoryRide, "status" | "fareCents" | "currency">): { amount: string; charged: boolean } {
  return { amount: formatFare(ride.fareCents, ride.currency), charged: ride.status === "completed" };
}

/** Status chip copy and tone (a `.chip--*` modifier). */
export const STATUS: Record<HistoryStatus, { text: string; tone: "muted" | "pending" }> = {
  completed: { text: "Completed", tone: "muted" },
  cancelled: { text: "Cancelled", tone: "pending" },
  no_driver: { text: "No driver", tone: "pending" },
};

/** Payment status copy and tone (a `.payment--*` modifier). */
export const PAYMENT: Record<HistoryPaymentStatus, { text: string; tone: "pending" | "ok" | "failed" | "none" }> = {
  pending: { text: "Processing payment", tone: "pending" },
  paid: { text: "Paid", tone: "ok" },
  failed: { text: "Payment failed", tone: "failed" },
  none: { text: "No charge", tone: "none" },
};
