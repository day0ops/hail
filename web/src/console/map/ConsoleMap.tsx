import { useEffect, useState } from "react";
import { MapView, useMap } from "../../map/MapView";
import { useTheme } from "../../theme/ThemeProvider";
import { useConsoleQueries } from "../useConsoleQueries";
import { useOpsFleet, type FleetState } from "../useOpsFleet";
import { GuestLabels } from "./GuestLabels";
import { exposeMap } from "./mapHandle";
import { SERVICE_AREA_BOUNDS } from "./serviceArea";
import { useFleetAnimation } from "./useFleetAnimation";
import { useTripLegs } from "./useTripLegs";

/** The mesh closes the stream when a scenario changes a waypoint-wide policy, and it is back in about a second. */
const LOST_STREAM_MS = 2_000;

const OPENING = { bounds: SERVICE_AREA_BOUNDS, padding: 24 };

/**
 * The console's map slot: every live car and trip over the whole service
 * area, with a legend, zoom buttons and labels for guest riders. An overlay
 * covers it while the fleet it shows is out of date.
 */
export function ConsoleMap() {
  const { status, ...fleet } = useOpsFleet();
  const { evidence } = useConsoleQueries();
  // After a failed poll the last answer may be long out of date.
  const replaying = evidence.isSuccess && evidence.data.scenarios.replay.rebuilding === true;
  const lost = useLasting(status === "reconnecting" || status === "unavailable", LOST_STREAM_MS);
  const rebuilding = replaying || lost;

  return (
    <div className="console__map" data-slot="map">
      <MapView opening={OPENING} allDrivableRoads>
        <Fleet {...fleet} />
        <ZoomControl />
      </MapView>
      <Legend />
      {rebuilding && (
        <div className="console__rebuilding" role="status">
          <span className="console__rebuilding-card">
            <span className="spinner" aria-hidden="true" />
            Rebuilding read model
          </span>
        </div>
      )}
    </div>
  );
}

/** True once value has stayed true for ms. */
function useLasting(value: boolean, ms: number): boolean {
  const [lasting, setLasting] = useState(false);
  useEffect(() => {
    if (!value) return;
    const timer = setTimeout(() => setLasting(true), ms);
    return () => {
      clearTimeout(timer);
      setLasting(false);
    };
  }, [value, ms]);
  return value && lasting;
}

function Fleet({ trips, drivers, snapshots }: FleetState) {
  const map = useMap();
  const { theme } = useTheme();
  const legs = useTripLegs(trips, drivers);
  useFleetAnimation({ trips, drivers, legs, snapshots }, theme);
  useEffect(() => (map ? exposeMap(map) : undefined), [map]);
  return <GuestLabels trips={trips} drivers={drivers} legs={legs} />;
}

function Legend() {
  return (
    <ul className="console__float console__legend">
      <li>
        <span className="console__legend-car console__legend-car--trip" />
        On a trip
      </li>
      <li>
        <span className="console__legend-car" />
        Idle
      </li>
      <li>
        <span className="console__legend-guest" />
        Guest rider
      </li>
    </ul>
  );
}

function ZoomControl() {
  const map = useMap();
  return (
    <div className="console__float console__zoom">
      <button type="button" aria-label="Zoom in" onClick={() => map?.zoomIn()}>
        <ZoomIcon d="M8 2.5v11M2.5 8h11" />
      </button>
      <button type="button" aria-label="Zoom out" onClick={() => map?.zoomOut()}>
        <ZoomIcon d="M2.5 8h11" />
      </button>
    </div>
  );
}

function ZoomIcon({ d }: { d: string }) {
  return (
    <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
      <path d={d} />
    </svg>
  );
}
