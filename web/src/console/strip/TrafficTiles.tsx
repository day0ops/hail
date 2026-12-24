import type { UseQueryResult } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import type { EvidenceTiles, EvidenceView, ScenarioView } from "../api";
import { formatCount } from "../evidence/format";
import { Sparkline, type Samples } from "./Sparkline";

const SAMPLES = 15;
/** Trips a minute counts bookings over a sliding minute, which at 2 to 3 bookings a minute changes about every 12 s. */
const SAMPLE_EVERY_MS = 10_000;

/** The last answer in one SAMPLE_EVERY_MS slot of the clock. */
interface Sample {
  slot: number;
  tiles: EvidenceTiles;
}

/**
 * The last SAMPLES slots' values, one per slot however often the caller
 * renders. A slot without a good answer is null.
 */
function useSamples({ isSuccess, data, dataUpdatedAt, errorUpdatedAt }: UseQueryResult<EvidenceView>): (key: keyof EvidenceTiles) => Samples {
  const [samples, setSamples] = useState<Sample[]>([]);
  const now = Math.floor(Math.max(dataUpdatedAt, errorUpdatedAt) / SAMPLE_EVERY_MS);
  let current = samples;
  const slot = Math.floor(dataUpdatedAt / SAMPLE_EVERY_MS);
  const newest = samples.at(-1);
  if (isSuccess && (newest?.slot !== slot || newest.tiles !== data.tiles)) {
    current = [...samples.filter((s) => s.slot !== slot), { slot, tiles: data.tiles }].slice(-SAMPLES);
    setSamples(current);
  }
  return (key) => Array.from({ length: SAMPLES }, (_, i) => current.find((s) => s.slot === now - SAMPLES + 1 + i)?.tiles[key] ?? null);
}

/** The always-on rates of trips and of the mesh's 4xx and 5xx answers. */
export function TrafficTiles({ evidence, scenarios }: { evidence: UseQueryResult<EvidenceView>; scenarios: ScenarioView[] | undefined }) {
  const samples = useSamples(evidence);
  // After a failed poll the last answer may be long out of date.
  const tiles = evidence.isSuccess ? evidence.data.tiles : undefined;
  const lockedDown = scenarios?.some((s) => s.name === "zero-trust" && s.currentStep >= 2);
  const expected = lockedDown && tiles?.http4xxPerMinute != null;
  return (
    <section className="strip__traffic" aria-labelledby="traffic-label">
      <div className="strip__head">
        <h2 id="traffic-label" className="label">
          Mesh traffic
        </h2>
        {/* Counted, not isError: every retry of a first load goes back to pending. */}
        {!evidence.isSuccess && evidence.errorUpdateCount > 0 && <span className="strip__stale">No live numbers, retrying…</span>}
      </div>
      <div className="tiles">
        <Tile label="Trips / min" value={tiles?.tripsPerMinute}>
          <Sparkline samples={samples("tripsPerMinute")} tone="accent" label="Trips a minute, last two and a half minutes" />
        </Tile>
        <Tile label="4xx / min" value={tiles?.http4xxPerMinute} expected={expected}>
          {expected && <small>403s expected during <span>lock-down</span></small>}
        </Tile>
        <Tile label="5xx / min" value={tiles?.http5xxPerMinute}>
          <Sparkline samples={samples("http5xxPerMinute")} tone="muted" label="5xx answers a minute, last two and a half minutes" />
        </Tile>
      </div>
    </section>
  );
}

interface TileProps {
  label: string;
  value: number | null | undefined;
  /** Errors a running scenario causes on purpose. */
  expected?: boolean;
  /** What stands under the value. */
  children: ReactNode;
}

function Tile({ label, value, expected, children }: TileProps) {
  return (
    <div className={expected ? "tile tile--expected" : "tile"}>
      <span className="tile__label">{label}</span>
      <b>{formatCount(value)}</b>
      <div className="tile__foot">{children}</div>
    </div>
  );
}
