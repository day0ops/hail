import type { Egress } from "../api";
import { formatCount, UNKNOWN } from "./format";
import { EvidenceRow, ProbeRow } from "./ProbeRow";
import type { Run } from "./runs";

/** The rogue pod's upload to an outside host, next to the payments that must keep going out. */
export function EgressStatus({ egress, run }: { egress: Egress | undefined; run: Run }) {
  const captures = egress?.capturesPerMinute;
  return (
    <ul className="probes">
      <ProbeRow title="Exfiltrate to exfil.example" detail="last try, rogue via egress waypoint" name="exfil" result={egress?.exfil} run={run} />
      <EvidenceRow title="Payments to api.paystub.example" detail="captures in the last minute">
        <span className={captures ? "evidence__chip evidence__chip--ok" : "evidence__chip"}>{captures === undefined ? UNKNOWN : `${formatCount(captures)} / min`}</span>
      </EvidenceRow>
    </ul>
  );
}
