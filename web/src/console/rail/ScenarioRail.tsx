import { useState } from "react";
import type { ScenarioView } from "../api";
import { useConsoleQueries } from "../useConsoleQueries";
import { ScenarioCard } from "./ScenarioCard";

/** The order the demo tells its story in; ops-api lists scenarios by name. */
const DEMO_ORDER = ["zero-trust", "pricing-canary", "identity-routing", "dispatch-mirror", "fault-injection", "resilience", "egress-control", "replay"];

/** Scenarios missing from DEMO_ORDER go last, in the server's order. */
function inDemoOrder(scenarios: ScenarioView[]): ScenarioView[] {
  const rank = ({ name }: ScenarioView) => (DEMO_ORDER.includes(name) ? DEMO_ORDER.indexOf(name) : DEMO_ORDER.length);
  return scenarios.toSorted((a, b) => rank(a) - rank(b));
}

/** The console's right rail: one card per scenario, at most one of them expanded. */
export function ScenarioRail() {
  const { scenarios } = useConsoleQueries();
  const [expanded, setExpanded] = useState<string | null>(null);

  const { data } = scenarios;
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
