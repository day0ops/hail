import type { ReactNode } from "react";
import type { EvidenceView, ScenarioView } from "../api";
import { EgressStatus } from "./EgressStatus";
import { MatchingStats } from "./MatchingStats";
import { MirrorEtas } from "./MirrorEtas";
import { ProbeList } from "./ProbeList";
import { QuotesByTier } from "./QuotesByTier";
import { QuotesSplit } from "./QuotesSplit";
import { ReplayStatus } from "./ReplayStatus";
import type { Run } from "./runs";

interface EvidenceWidgetProps {
  scenario: ScenarioView;
  /** The current answer; undefined while there is none, which shows every value as unknown. */
  evidence: EvidenceView | undefined;
  run: Run;
}

function widget({ scenario, evidence, run }: EvidenceWidgetProps): { caption: string; body: ReactNode } | null {
  const data = evidence?.scenarios;
  switch (scenario.evidence) {
    case "quotes":
      return { caption: "Quotes in the last minute", body: <QuotesSplit quotes={data?.quotes} /> };
    case "quotesByTier":
      return { caption: "Quotes by tier in the last minute", body: <QuotesByTier tiers={data?.quotesByTier} /> };
    case "matching": {
      const retries = scenario.name === "resilience" && scenario.currentStep >= 2;
      // While the fault is still on, a value back within its threshold is only between two bad trips.
      const recovering = retries || !run.on;
      return {
        caption: retries ? "Matching, with retries" : "Matching",
        body: <MatchingStats matching={data?.matching} retries={retries} wasBad={recovering ? run.bad : []} />,
      };
    }
  }
  // The rest say nothing before their scenario starts: they would show the last run's results as this one's.
  if (!run.on) return null;
  switch (scenario.evidence) {
    case "mirror":
      return { caption: "v1 serves, v2 shadows", body: <MirrorEtas mirror={data?.mirror} /> };
    case "probes":
      return { caption: "Last attack", body: <ProbeList probes={data?.probes} run={run} /> };
    case "egress":
      return { caption: "Traffic leaving the mesh", body: <EgressStatus egress={data?.egress} run={run} /> };
    case "replay":
      return { caption: "Query service", body: <ReplayStatus replay={data?.replay} run={run} /> };
    default:
      return null;
  }
}

/** The live numbers that show a scenario's effect, or nothing while they would mean nothing. */
export function EvidenceWidget(props: EvidenceWidgetProps) {
  const shown = widget(props);
  if (!shown) return null;
  return (
    <div className="evidence">
      <p className="evidence__caption">{props.evidence ? shown.caption : <span className="evidence__stale">No live numbers, retrying…</span>}</p>
      {shown.body}
    </div>
  );
}
