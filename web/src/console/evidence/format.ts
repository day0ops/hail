import type { ProbeResult, VersionCounts } from "../api";

/** Shown for a value that is not known. */
export const UNKNOWN = "-";

type Maybe<T> = T | null | undefined;

/** Each version's whole percentage, always adding up to 100; null without quotes. */
export function splitPercent({ v1, v2 }: VersionCounts): VersionCounts | null {
  const total = v1 + v2;
  if (total === 0) return null;
  let share = Math.round((v2 / total) * 100);
  // 0% and 100% say a version answered nothing, so rounding alone must not reach them.
  if (v1 > 0 && v2 > 0) share = Math.min(99, Math.max(1, share));
  return { v1: 100 - share, v2: share };
}

/** A count or a per-minute rate as a whole number. */
export function formatCount(n: Maybe<number>): string {
  if (n == null) return UNKNOWN;
  return n > 0 && n < 0.5 ? "<1" : Math.round(n).toLocaleString("en-US");
}

/** Milliseconds as "380 ms", or "12.4 s" from a second up. */
export function formatDuration(ms: Maybe<number>): string {
  if (ms == null) return UNKNOWN;
  return ms < 1000 ? `${Math.round(ms)} ms` : `${(ms / 1000).toFixed(1)} s`;
}

/** Seconds as "2m 05s". */
export function formatEta(seconds: Maybe<number>): string {
  if (seconds == null) return UNKNOWN;
  const s = Math.round(seconds);
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, "0")}s`;
}

/** A 0 to 1 rate as a percentage, rounded down so only a perfect one reads 100% and none crosses a threshold. */
export function formatRate(rate: Maybe<number>): string {
  // The epsilon undoes float error: 0.57 * 1000 is just under 570.
  return rate == null ? UNKNOWN : `${Math.floor(rate * 1000 + 1e-6) / 10}%`;
}

/** A probe's result in a few characters, from the detail rogue reports. */
export function probeLabel({ outcome, detail }: ProbeResult): string {
  const status = /^\d{3}\b/.exec(detail)?.[0];
  if (outcome === "error") return status ? `Error ${status}` : "Error";
  if (outcome === "denied") {
    if (detail.startsWith("403 RBAC")) return "403 RBAC";
    return detail === "connection reset (L4)" ? "L4 reset" : (status ?? "Blocked");
  }
  const events = /^read (\d+) trip events/.exec(detail)?.[1];
  if (events === undefined) return status ?? "Allowed";
  if (events === "0") return "connected, 0 events";
  return events === "1" ? "1 event" : `${events} events`;
}
