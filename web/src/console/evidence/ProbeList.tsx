import type { ProbeResult } from "../api";
import { ProbeRow } from "./ProbeRow";
import type { Run } from "./runs";

const PROBES = [
  { name: "history-forge", title: "Read a stranger's ride history", detail: "forged x-rider-id → history-service" },
  { name: "trip-complete", title: "Complete a rider's trip", detail: "POST /rides/…/complete → trip-service" },
  { name: "nats-dump", title: "Dump rider events from NATS", detail: "connect nats:4222" },
];

/** What each of the rogue pod's attacks got back. */
export function ProbeList({ probes, run }: { probes: Record<string, ProbeResult> | undefined; run: Run }) {
  return (
    <ul className="probes">
      {PROBES.map((p) => (
        <ProbeRow key={p.name} {...p} result={probes?.[p.name]} run={run} />
      ))}
    </ul>
  );
}
