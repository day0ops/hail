import { PeekEnd } from "../components/BottomSheet";
import type { LngLat } from "../map/interpolate";
import { formatCountdown, formatDistance, simulatedLegSeconds } from "./countdown";
import { PlaceSearch } from "./PlaceSearch";
import type { Place } from "./types";

/** Which plan field a pick or search applies to. */
export type PlanField = "pickup" | "dropoff";

/** Route preview state for the chosen pair. */
export type Preview =
  | { status: "idle" }
  | { status: "loading" }
  | { status: "ready"; distanceMeters: number }
  | { status: "error"; message: string };

interface PlanPanelProps {
  pickup: Place | null;
  dropoff: Place | null;
  onChange: (field: PlanField, place: Place) => void;
  onSwap: () => void;
  /** The field the next map click fills. */
  target: PlanField;
  onTarget: (field: PlanField) => void;
  preview: Preview;
  /** A map pick in progress or its friendly failure. */
  pick: { status: "idle" } | { status: "loading" } | { status: "error"; message: string };
  near?: LngLat;
  onContinue: () => void;
}

/** Plan step: pickup and drop-off search, map picks and the route summary. */
export function PlanPanel({ pickup, dropoff, onChange, onSwap, target, onTarget, preview, pick, near, onContinue }: PlanPanelProps) {
  const ready = preview.status === "ready" && pickup && dropoff;
  return (
    <div className="stage">
      <p className="label">Plan your ride</p>
      <h1 className="headline">Where to?</h1>
      <PeekEnd />

      <div className="plan">
        <div className="plan__fields">
          <span className="plan__rail" aria-hidden="true">
            <span className="stops__dot" />
            <span className="plan__line" />
            <span className="stops__square" />
          </span>
          <div className="plan__inputs">
            <PlaceSearch
              label="Pickup"
              placeholder="Search pickup"
              value={pickup}
              near={near}
              active={target === "pickup"}
              onFocus={() => onTarget("pickup")}
              onSelect={(p) => onChange("pickup", p)}
            />
            <span className="plan__divider" aria-hidden="true" />
            <PlaceSearch
              label="Drop-off"
              placeholder="Search destination"
              value={dropoff}
              near={near}
              active={target === "dropoff"}
              onFocus={() => onTarget("dropoff")}
              onSelect={(p) => onChange("dropoff", p)}
            />
          </div>
          <button
            type="button"
            className="icon-btn plan__swap"
            aria-label="Swap pickup and drop-off"
            onClick={onSwap}
            disabled={!pickup || !dropoff}
          >
            <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d="M7 4v16M3 8l4-4 4 4M17 20V4M13 16l4 4 4-4" />
            </svg>
          </button>
        </div>
      </div>

      <div className="plan__status" aria-live="polite">
        {pick.status === "error" ? (
          <p className="alert" role="alert">
            {pick.message}
          </p>
        ) : preview.status === "error" ? (
          <p className="alert" role="alert">
            {preview.message}
          </p>
        ) : pick.status === "loading" ? (
          <p className="hint">Finding that spot</p>
        ) : preview.status === "loading" ? (
          <p className="hint">Finding the best route</p>
        ) : ready ? (
          <p className="hint hint--strong">
            {formatDistance(preview.distanceMeters)} · about {formatCountdown(simulatedLegSeconds(preview.distanceMeters, "trip"))} trip
          </p>
        ) : (
          <p className="hint">Or click the map to set your {target === "pickup" ? "pickup" : "drop-off"}.</p>
        )}
      </div>

      <div className="actions">
        <button type="button" className="btn btn--primary btn--block" disabled={!ready} onClick={onContinue}>
          See price
        </button>
      </div>
    </div>
  );
}
