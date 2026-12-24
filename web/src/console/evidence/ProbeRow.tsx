import type { ReactNode } from "react";
import type { ProbeResult } from "../api";
import { probeLabel, UNKNOWN } from "./format";
import { fromThisRun, type Run } from "./runs";

/** One line of evidence: what was tried, how, and a chip with the outcome. */
export function EvidenceRow({ title, detail, children }: { title: string; detail: string; children: ReactNode }) {
  return (
    <li className="probe">
      <span className="probe__name">
        {title}
        <small>{detail}</small>
      </span>
      {children}
    </li>
  );
}

interface ProbeRowProps {
  title: string;
  detail: string;
  /** The probe's name in ops-api. */
  name: string;
  result: ProbeResult | null | undefined;
  run: Run;
}

/** A rogue probe's result, next to its first one of the run if the mesh has since answered differently. */
export function ProbeRow({ title, detail, name, result, run }: ProbeRowProps) {
  const current = result && fromThisRun(run, name, result.at) ? result : null;
  const first = run.first[name];
  const changed = current && first && current.outcome !== "error" && current.outcome !== first.outcome;
  return (
    <EvidenceRow title={title} detail={detail}>
      {changed && (
        <span className="probe__first">
          <span className="sr-only">First result: </span>
          <s>{probeLabel(first)}</s>
        </span>
      )}
      {current ? <ProbeChip result={current} /> : <span className="evidence__chip">{UNKNOWN}</span>}
    </EvidenceRow>
  );
}

const MEANING = { allowed: "Got through: ", denied: "Blocked: ", error: "" };

function ProbeChip({ result }: { result: ProbeResult }) {
  return (
    <span className={`evidence__chip evidence__chip--${result.outcome}`} title={result.detail}>
      <span className="sr-only">{MEANING[result.outcome]}</span>
      {probeLabel(result)}
    </span>
  );
}
