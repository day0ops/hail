import type { Mirror } from "../api";
import { formatCount, formatEta } from "./format";
import { Stat } from "./Stat";

/** Both matchers' pickup ETAs over the same live traffic. */
export function MirrorEtas({ mirror }: { mirror: Mirror | undefined }) {
  const { v1, v2 } = mirror?.etaP50Seconds ?? { v1: null, v2: null };
  const faster = v1 !== null && v2 !== null && Math.round(v2) < Math.round(v1);
  return (
    <dl className="stats">
      <Stat label="v1 pickup ETA p50" value={formatEta(v1)} />
      <Stat label="v2 pickup ETA p50" value={formatEta(v2)} tone={faster ? "ok" : undefined} />
      <Stat label="Requests mirrored to v2 / min (real assignments stay on v1)" value={formatCount(mirror?.mirroredPerMinute)} wide />
    </dl>
  );
}
