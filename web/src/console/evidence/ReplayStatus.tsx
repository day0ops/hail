import type { Replay } from "../api";
import { formatCount, formatDuration } from "./format";
import { fromThisRun, type Run } from "./runs";
import { Stat } from "./Stat";

/** The read model's rebuild while it runs, then what the last replica to finish replayed. */
export function ReplayStatus({ replay, run }: { replay: Replay | undefined; run: Run }) {
  if (replay?.rebuilding) {
    return (
      <div className="replay">
        <span className="spinner" aria-hidden="true" />
        Rebuilding read model…
      </div>
    );
  }
  const last = replay?.lastReplay;
  const done = last && fromThisRun(run, "replay", last.at) ? last : null;
  const complete = done !== null && done.replayed === done.total;
  return (
    <dl className="stats">
      <Stat
        label="Events replayed"
        value={
          <>
            {formatCount(done?.replayed)}
            {done && !complete && <small> of {formatCount(done.total)}</small>}
          </>
        }
      />
      <Stat label="Took" value={formatDuration(done?.durationMs)} tone={complete ? "ok" : undefined} note={complete ? "complete" : undefined} />
    </dl>
  );
}
