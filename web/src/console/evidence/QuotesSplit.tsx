import type { VersionCounts } from "../api";
import { formatCount, splitPercent, UNKNOWN } from "./format";
import { SplitBar } from "./SplitBar";

/** The share and number of quotes each pricing version answered. */
export function QuotesSplit({ quotes }: { quotes: VersionCounts | undefined }) {
  const split = quotes && splitPercent(quotes);
  const version = (v: "v1" | "v2") => (
    <span>
      {v} <b>{split ? `${split[v]}%` : UNKNOWN}</b> · {formatCount(quotes?.[v])}
    </span>
  );
  return (
    <>
      <SplitBar counts={quotes} />
      <div className="split__legend">
        {version("v1")}
        {version("v2")}
      </div>
    </>
  );
}

/** The split as a thin bar for a collapsed card. Every quote has a tier, so it also sums the tiers. */
export function QuotesGlance({ quotes }: { quotes: VersionCounts | undefined }) {
  const split = quotes && splitPercent(quotes);
  return (
    <div className="scenario__glance">
      <SplitBar counts={quotes} thin />
      <span className="sr-only">Quotes in the last minute: {split ? `v1 ${split.v1}%, v2 ${split.v2}%` : "unknown"}</span>
    </div>
  );
}
