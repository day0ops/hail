import type { Matching } from "../api";
import { formatCount, formatDuration, formatRate, UNKNOWN } from "./format";
import { pastThreshold, type Threshold } from "./runs";
import { Stat } from "./Stat";

interface MatchingStatsProps {
  matching: Matching | undefined;
  /** Show what the retry policy does instead of failures and searching trips. */
  retries: boolean;
  /** Values that show as recovered once they are back within their threshold. */
  wasBad: Threshold[];
}

/** How well trips are being matched to drivers. */
export function MatchingStats({ matching, retries, wasBad }: MatchingStatsProps) {
  const past = matching ? pastThreshold(matching) : [];
  const watched = (key: Threshold, label: string, value: string) => {
    if (past.includes(key)) return <Stat label={label} value={value} tone="bad" note="past the threshold" />;
    if (wasBad.includes(key) && value !== UNKNOWN) return <Stat label={label} value={value} tone="ok" note="recovered" />;
    return <Stat label={label} value={value} />;
  };
  const timeToMatch = watched("timeToMatch", "Time to match p50", formatDuration(matching?.timeToMatchP50Ms));
  const successRate = watched("successRate", "Success rate", formatRate(matching?.matchSuccessRate));

  return retries ? (
    <dl className="stats">
      {successRate}
      {timeToMatch}
      <Stat label="Retries / min" value={formatCount(matching?.retriesPerMinute)} />
      <Stat label="Pods ejected" value={formatCount(matching?.ejectionsActive)} />
    </dl>
  ) : (
    <dl className="stats">
      {watched("searching", "Still searching", formatCount(matching?.searching))}
      {timeToMatch}
      <Stat label="Match failures / min" value={formatCount(matching?.matchFailuresPerMinute)} />
      {successRate}
    </dl>
  );
}
