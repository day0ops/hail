import { useApi } from "../../api/ApiScope";
import { resetDemo } from "../api";
import { formatDuration } from "../evidence/format";
import { SessionDialog, type SessionDialogEvents } from "./SessionDialog";

/** Confirms and runs a reset, which keeps the guests. */
export function ResetDialog(events: SessionDialogEvents) {
  const api = useApi();
  return (
    <SessionDialog
      title="Reset the demo?"
      body="Reverts every scenario, restarts the simulators and clears live trips. Guests stay joined."
      confirm="Reset"
      running="Resetting the demo"
      request={async (signal) => `Demo reset in ${formatDuration((await resetDemo(api, signal)).durationMs)}`}
      {...events}
    />
  );
}
