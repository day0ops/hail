import type { QuotesByTier as Tiers, VersionCounts } from "../api";
import { splitPercent, UNKNOWN } from "./format";
import { SplitBar } from "./SplitBar";

/** Which pricing version answers each rider tier. */
export function QuotesByTier({ tiers }: { tiers: Tiers | undefined }) {
  return (
    <ul className="tiers">
      <Tier name="Beta" counts={tiers?.beta} />
      <Tier name="Standard" counts={tiers?.standard} />
    </ul>
  );
}

function Tier({ name, counts }: { name: string; counts: VersionCounts | undefined }) {
  const split = counts && splitPercent(counts);
  const most = split && (split.v2 >= 50 ? "v2" : "v1");
  return (
    <li className="tiers__row">
      <span>{name}</span>
      <SplitBar counts={counts} />
      <b>{split && most ? `${split[most]}% ${most}` : UNKNOWN}</b>
    </li>
  );
}
