import { useState } from "react";

interface TripActionsProps {
  /** Cancels the ride; omitted once cancelling is no longer allowed. */
  onCancel?: () => Promise<void>;
}

function MessageIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z" />
    </svg>
  );
}

function ShareIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M12 3v12M7 8l5-5 5 5M5 14v5a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2v-5" />
    </svg>
  );
}

/**
 * Message, Share and Cancel. Message and Share are placeholders in this demo;
 * Cancel asks once before cancelling.
 */
export function TripActions({ onCancel }: TripActionsProps) {
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);

  const cancel = async () => {
    if (!onCancel) return;
    setBusy(true);
    setNote(null);
    try {
      await onCancel();
    } catch (err) {
      setNote(err instanceof Error && err.message ? err.message : "We couldn't cancel. Try again.");
      setConfirming(false);
    } finally {
      setBusy(false);
    }
  };

  if (confirming && onCancel) {
    return (
      <div className="confirm" role="group" aria-label="Cancel this ride?">
        <p className="confirm__text">Cancel this ride?</p>
        <div className="actions">
          <button type="button" className="btn btn--ghost" onClick={() => setConfirming(false)} autoFocus>
            Keep ride
          </button>
          <button type="button" className="btn btn--danger" onClick={() => void cancel()} aria-busy={busy} disabled={busy}>
            {busy ? "Cancelling" : "Cancel ride"}
          </button>
        </div>
      </div>
    );
  }

  return (
    <>
      <div className="actions">
        <button type="button" className="btn btn--ghost" onClick={() => setNote("Messaging is off in this demo.")}>
          <MessageIcon />
          Message
        </button>
        <button type="button" className="btn btn--ghost" onClick={() => setNote("Trip sharing is off in this demo.")}>
          <ShareIcon />
          Share
        </button>
        {onCancel && (
          <button type="button" className="btn btn--ghost btn--muted-danger" onClick={() => setConfirming(true)}>
            Cancel
          </button>
        )}
      </div>
      {note && (
        <p className="hint hint--center" role="status">
          {note}
        </p>
      )}
    </>
  );
}
