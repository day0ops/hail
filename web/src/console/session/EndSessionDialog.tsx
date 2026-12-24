import { useState } from "react";
import { useApi } from "../../api/ApiScope";
import { endSession } from "../api";
import { formatDuration } from "../evidence/format";
import { countGuests, guestsRemoved } from "./failure";
import { SessionDialog, type SessionDialogEvents } from "./SessionDialog";

const add = (a: number | null, b: number | null) => (a === null || b === null ? null : a + b);

/** Confirms and runs an end session: a new join code, no guests, then a reset. */
export function EndSessionDialog(events: SessionDialogEvents) {
  const api = useApi();
  // A retry's own count misses the guests that a failed try had already removed.
  const [removed, setRemoved] = useState<number | null>(0);

  const request = async (signal: AbortSignal) => {
    try {
      const { guestsDeleted, reset } = await endSession(api, signal);
      const total = add(removed, guestsDeleted);
      return `Session ended · ${total === null ? "every guest" : countGuests(total)} removed · reset in ${formatDuration(reset.durationMs)}`;
    } catch (err) {
      setRemoved(add(removed, guestsRemoved(err)));
      throw err;
    }
  };

  return (
    <SessionDialog
      title="End the session?"
      body="Rotates the join code, removes every guest and their rides, then resets the demo."
      confirm="End session"
      danger
      running="Ending the session"
      request={request}
      removed={removed}
      {...events}
    />
  );
}
