import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useRef } from "react";
import { Dialog } from "../../components/Dialog";
import type { ResetStep } from "../api";
import { useConsoleNotice } from "../ConsoleNotice";
import { formatDuration } from "../evidence/format";
import { JOIN_CODE_KEY, SCENARIOS_KEY } from "../useConsoleQueries";
import { describeFailure, stepName } from "./failure";
import { SessionProgress } from "./SessionProgress";
import { SESSION_KEY } from "./useSessionRunning";

/** ops-api answers within 85 s, and the gateway ends the request at 90 s. */
const TIMEOUT_MS = 90_000;

/** What a session dialog tells its opener. */
export interface SessionDialogEvents {
  onClose: () => void;
  /** The demo was reset, and the cached scenarios show it. */
  onReset: () => void;
}

interface SessionDialogProps extends SessionDialogEvents {
  title: string;
  body: string;
  confirm: string;
  danger?: boolean;
  /** The title while the request runs. */
  running: string;
  /** Sends the request and resolves with the notice for its success. */
  request: (signal: AbortSignal) => Promise<string>;
  /** Guests removed over every failed try, for an end session; see describeFailure. */
  removed?: number | null;
}

/**
 * Confirms and runs a reset or an end session. It cannot be closed while the
 * request runs, closes itself on success, and stays open on a failure to show
 * what is known and offer a retry.
 */
export function SessionDialog({ title, body, confirm, danger, running, request, removed, onClose, onReset }: SessionDialogProps) {
  const client = useQueryClient();
  const notify = useConsoleNotice();
  const heading = useRef<HTMLHeadingElement>(null);
  const sending = useRef(false);

  const { mutate, status, error } = useMutation({
    mutationKey: SESSION_KEY,
    mutationFn: () => request(AbortSignal.timeout(TIMEOUT_MS)),
    onSuccess: async (notice) => {
      await client.invalidateQueries({ queryKey: SCENARIOS_KEY });
      onReset();
      notify({ tone: "ok", title: notice });
      onClose();
    },
    onSettled: () => {
      sending.current = false;
      // A failed run has changed things too.
      void client.invalidateQueries({ queryKey: ["ops"] });
      void client.invalidateQueries({ queryKey: JOIN_CODE_KEY });
    },
  });

  // The pressed button is disabled or gone, which would drop the focus. Enter does nothing on a heading.
  useLayoutEffect(() => {
    if (status !== "idle") heading.current?.focus();
  }, [status]);

  const send = () => {
    // A second click can land before the first has rendered.
    if (sending.current) return;
    sending.current = true;
    mutate();
  };

  const pending = status === "pending";
  const failure = status === "error" ? describeFailure(error, removed) : null;
  return (
    <Dialog
      label={title}
      onClose={() => {
        if (!pending) onClose();
      }}
    >
      <div className="session">
        {/* Focusable only once it says what changed, or it would take the initial focus from Cancel. */}
        <h2 ref={heading} tabIndex={status === "idle" ? undefined : -1} className="session__title">
          {failure ? failure.title : pending ? running : title}
        </h2>
        {pending ? <SessionProgress /> : <p className="session__body">{failure ? failure.detail : body}</p>}
        {failure && failure.steps.length > 0 && <Steps steps={failure.steps} />}
        <div className="actions">
          {/* First, so it takes the initial focus: a stray Enter only cancels. */}
          <button type="button" className="btn btn--ghost" disabled={pending} onClick={onClose}>
            {failure ? "Close" : "Cancel"}
          </button>
          <button type="button" className={`btn ${danger ? "session__danger" : "btn--primary"}`} disabled={pending} onClick={send}>
            {failure ? "Retry" : confirm}
          </button>
        </div>
      </div>
    </Dialog>
  );
}

function Steps({ steps }: { steps: ResetStep[] }) {
  return (
    <ul className="session__steps" aria-label="Steps">
      {steps.map(({ name, durationMs, failed }) => (
        <li key={name} className={failed ? "session__step session__step--failed" : "session__step"}>
          <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d={failed ? "M3 3l6 6M9 3 3 9" : "M2 6.5 4.8 9 10 3.5"} />
          </svg>
          <span>
            {stepName(name)}
            {failed && <span className="sr-only"> (failed)</span>}
          </span>
          <span>{formatDuration(durationMs)}</span>
        </li>
      ))}
    </ul>
  );
}
