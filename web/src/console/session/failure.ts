import { ApiError } from "../../api/client";
import { ResetFailedError, type ResetFailure, type ResetStep } from "../api";

/** What a failed reset or end session tells the presenter. */
export interface FailureView {
  title: string;
  /** The state the demo is in, as far as it is known. */
  detail: string;
  steps: ResetStep[];
}

const STEP_NAMES: Record<string, string> = {
  "lock-engine": "Engine lock",
  "rotate-code": "Change the join code",
  "delete-guests": "Remove guests",
  "revert-scenarios": "Revert scenarios",
  "stop-simulators": "Stop simulators",
  "purge-streams": "Clear live trips",
  "clear-counters": "Clear evidence",
  "delete-guest-rides": "Delete guest rides",
  "restart-services": "Restart services",
  "start-simulators": "Start simulators",
  "wait-available": "Wait for services",
};

/** A step's name for the presenter, or the server's own for one this page does not know. */
export const stepName = (name: string): string => STEP_NAMES[name] ?? name;

/** What a failure at each step leaves behind. */
const STATE_AFTER: Record<string, string> = {
  "lock-engine": "Another step or reset was still running. Nothing was changed.",
  "rotate-code": "The join code may have changed. No guests were removed and the demo was not reset.",
  "delete-guests": "The join code changed, but some guests may still be joined. The demo was not reset.",
  "revert-scenarios": "Some scenarios may still be active. Live trips were not cleared.",
  "stop-simulators": "The scenarios are reverted. Live trips were not cleared.",
  "purge-streams": "The scenarios are reverted. Live trips may be only partly cleared.",
  "delete-guest-rides": "The scenarios are reverted. Guest rides may remain in the history, and the map may show old trips.",
  "restart-services": "The scenarios are reverted, but the map may show old trips.",
  "start-simulators": "Everything is cleared, but the simulators may still be stopped.",
  "wait-available": "Everything is cleared, but some services were not ready in time.",
};

const BEFORE_RESET = ["lock-engine", "rotate-code", "delete-guests"];

const MAY_BE_RUNNING = "It may still be running. Retry is safe: it waits for that run to finish, then starts over.";

/** "1 guest" or "12 guests". */
export const countGuests = (n: number): string => `${n} ${n === 1 ? "guest" : "guests"}`;

/**
 * How many guests a failed end session removed; null when that is not known.
 * A failed delete-guests always reports 0, whatever it had removed by then.
 */
export function guestsRemoved(err: unknown): number | null {
  if (err instanceof ResetFailedError) return err.failure.failedStep === "delete-guests" ? null : (err.failure.guestsDeleted ?? null);
  return err instanceof ApiError && err.status < 500 ? 0 : null;
}

function stateAfter({ failedStep, steps }: ResetFailure, removed: number | null | undefined): string {
  const parts: string[] = [];
  if (removed !== undefined && !BEFORE_RESET.includes(failedStep)) {
    parts.push(`The join code changed and ${removed === null ? "every guest was" : `${countGuests(removed)} ${removed === 1 ? "was" : "were"}`} removed.`);
  }
  if (STATE_AFTER[failedStep]) parts.push(STATE_AFTER[failedStep]);
  if (failedStep !== "start-simulators" && steps.some((s) => s.failed && s.name === "start-simulators")) {
    parts.push("The simulators may still be stopped.");
  }
  return parts.join(" ");
}

/**
 * Describes a failed request without claiming more than the answer proves.
 * removed is the guests removed over every try of an end session, null when
 * not known; leave it out for a reset.
 */
export function describeFailure(err: unknown, removed?: number | null): FailureView {
  if (err instanceof ResetFailedError) {
    const { failure } = err;
    return { title: `Failed at ${stepName(failure.failedStep) || "an unknown step"}`, detail: stateAfter(failure, removed), steps: failure.steps };
  }
  if (err instanceof ApiError && err.status < 500) {
    const title = err.status === 403 ? "Presenter access only" : `Refused with HTTP ${err.status}`;
    return { title, detail: "This request changed nothing.", steps: [] };
  }
  // The gateway gives up after 90 s with a 504.
  const timedOut = err instanceof ApiError ? err.status === 504 : err instanceof DOMException && err.name === "TimeoutError";
  const title = timedOut ? "No answer after 90 s; check ops-api" : err instanceof ApiError ? `HTTP ${err.status} from the server` : "No answer from the server";
  return { title, detail: MAY_BE_RUNNING, steps: [] };
}
