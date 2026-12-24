import { useState } from "react";
import type { ScenarioView } from "../api";
import { EvidenceWidget } from "../evidence/EvidenceWidget";
import { NEW_RUN, useRuns } from "../evidence/runs";
import { QuotesGlance } from "../evidence/QuotesSplit";
import { useConsoleQueries } from "../useConsoleQueries";
import { ScenarioCard } from "./ScenarioCard";
import { useRunningStep } from "./useScenarioActions";

/** The evidence that splits quotes by pricing version, which a collapsed card shows as a bar. */
const QUOTE_EVIDENCE = ["quotes", "quotesByTier"];

/** The order the demo tells its story in; ops-api lists scenarios by name. */
const DEMO_ORDER = ["zero-trust", "pricing-canary", "identity-routing", "dispatch-mirror", "fault-injection", "resilience", "egress-control", "replay"];

/** Scenarios missing from DEMO_ORDER go last, in the server's order. */
function inDemoOrder(scenarios: ScenarioView[]): ScenarioView[] {
  const rank = ({ name }: ScenarioView) => (DEMO_ORDER.includes(name) ? DEMO_ORDER.indexOf(name) : DEMO_ORDER.length);
  return scenarios.toSorted((a, b) => rank(a) - rank(b));
}

/** The console's right rail: one card per scenario, at most one of them expanded. */
export function ScenarioRail() {
  const { scenarios, evidence } = useConsoleQueries();
  const [expanded, setExpanded] = useState<string | null>(null);
  const running = useRunningStep();

  const { data } = scenarios;
  // After a failed poll the last answer may be long out of date.
  const live = evidence.isSuccess ? evidence.data : undefined;
  const runs = useRuns(data ?? [], running?.op === "next" ? running.name : undefined, live);
  return (
    <aside className="console__rail" data-slot="rail" aria-labelledby="scenarios-label">
      <div className="rail__head">
        <h2 id="scenarios-label" className="label">
          Scenarios
        </h2>
        {data &&
          (scenarios.isError ? (
            <span className="rail__stale">Not updating, may be out of date</span>
          ) : (
            <span>{data.filter((s) => s.currentStep !== 0).length} active</span>
          ))}
      </div>
      {data ? (
        <div className="rail__cards">
          {inDemoOrder(data).map((scenario) => (
            <ScenarioCard
              key={scenario.name}
              scenario={scenario}
              expanded={expanded === scenario.name}
              onExpand={() => setExpanded(scenario.name)}
              onCollapse={() => setExpanded(null)}
              evidence={<EvidenceWidget scenario={scenario} evidence={live} run={runs[scenario.name] ?? NEW_RUN} />}
              glance={QUOTE_EVIDENCE.includes(scenario.evidence) && <QuotesGlance quotes={live?.scenarios.quotes} />}
            />
          ))}
        </div>
      ) : (
        // Counted, not isError: every retry of a first load goes back to pending.
        <p className="rail__state">{scenarios.errorUpdateCount > 0 ? "Can't load the scenarios. Retrying…" : "Loading scenarios…"}</p>
      )}
    </aside>
  );
}
