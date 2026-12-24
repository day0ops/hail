import { useConsoleQueries } from "../useConsoleQueries";
import { EventList } from "./EventList";
import { TrafficTiles } from "./TrafficTiles";

/**
 * The console's strip slot under the map: the live event list next to the
 * traffic tiles. The list follows the feed itself, so an event renders
 * nothing outside it.
 */
export function EventStrip() {
  const { scenarios, evidence } = useConsoleQueries();
  // A step that may be out of date must not explain the 4xx rate.
  const steps = scenarios.isSuccess ? scenarios.data : undefined;
  return (
    <div className="console__strip" data-slot="strip">
      <EventList scenarios={scenarios.data} />
      <TrafficTiles evidence={evidence} scenarios={steps} />
    </div>
  );
}
