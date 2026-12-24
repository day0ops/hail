import type { VersionCounts } from "../api";
import { splitPercent } from "./format";

/** Quotes by pricing version as one bar, v1 first; an empty track without quotes. */
export function SplitBar({ counts, thin = false }: { counts: VersionCounts | undefined; thin?: boolean }) {
  const split = counts && splitPercent(counts);
  return (
    <span className={thin ? "split split--thin" : "split"} aria-hidden="true">
      {split && (
        <>
          <i style={{ width: `${split.v1}%` }} />
          <i style={{ width: `${split.v2}%` }} />
        </>
      )}
    </span>
  );
}
