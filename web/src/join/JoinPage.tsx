import { useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError } from "../api/client";
import { joinRide, RateLimitedError } from "../api/join";
import * as guestSession from "../auth/guestSession";
import { GuestSessionEndedError } from "../auth/guestSession";
import { GuestCard } from "../components/GuestCard";

type Problem = "expired" | "full" | "unreachable";

type State = { kind: "ready" } | { kind: "busy"; label: "Joining" | "Resuming" } | { kind: "failed"; problem: Problem };

const MESSAGES: Record<Problem, string> = {
  expired: "This join code has expired. Ask the presenter for the current code.",
  full: "This ride is full right now. Try again in a little while.",
  unreachable: "We couldn't reach Hail. Check your connection and try again.",
};

function problemOf(err: unknown): Problem {
  if (err instanceof ApiError) {
    if (err.code === "invalid_code" || err.code === "invalid_request") return "expired";
    if (err.code === "guest_cap_reached") return "full";
  }
  return "unreachable";
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal.addEventListener("abort", () => clearTimeout(timer), { once: true });
  });
}

function initialState(code: string | undefined): State {
  const stored = guestSession.load();
  if (stored && !stored.ended) return { kind: "busy", label: "Resuming" };
  return code ? { kind: "ready" } : { kind: "failed", problem: "expired" };
}

/**
 * The audience entry point from the presenter's QR code: the Hail brand and
 * one "Start riding" button that joins as a guest and goes straight to /ride.
 * A guest already stored in this browser resumes instead of joining again.
 */
export function JoinPage({ code }: { code: string | undefined }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [state, setState] = useState<State>(() => initialState(code));
  const abortRef = useRef<AbortController | null>(null);

  const enterRide = useCallback(() => navigate({ to: "/ride", replace: true }), [navigate]);

  useEffect(() => {
    const abort = new AbortController();
    abortRef.current = abort;
    if (guestSession.load()?.ended === false) {
      // Refreshing proves the guest still exists before landing in /ride.
      guestSession.revalidate().then(
        () => !abort.signal.aborted && void enterRide(),
        (err: unknown) => {
          if (abort.signal.aborted) return;
          if (err instanceof GuestSessionEndedError) {
            setState(code ? { kind: "ready" } : { kind: "failed", problem: "expired" });
            return;
          }
          // Not known to be over: /ride keeps retrying the refresh on its own.
          console.warn("join: resume refresh failed", err);
          void enterRide();
        },
      );
    }
    return () => abort.abort();
  }, [code, enterRide]);

  const start = async () => {
    const signal = abortRef.current?.signal;
    if (!code || !signal) return;
    setState({ kind: "busy", label: "Joining" });
    for (;;) {
      try {
        const tokens = await joinRide(code, signal);
        if (signal.aborted) return;
        // Nothing cached for an earlier identity in this tab may show for the guest.
        queryClient.clear();
        guestSession.save(tokens, code);
        void enterRide();
        return;
      } catch (err) {
        if (signal.aborted) return;
        if (err instanceof RateLimitedError) {
          await sleep(err.retryAfterMs, signal);
          if (signal.aborted) return;
          continue;
        }
        console.warn("join:", err);
        setState({ kind: "failed", problem: problemOf(err) });
        return;
      }
    }
  };

  const busy = state.kind === "busy";
  const problem = state.kind === "failed" ? state.problem : null;

  return (
    <GuestCard label="Live demo" title="Ride along">
      <p className="subtle guest__copy">Book a ride across San Francisco from your phone. No account or app needed.</p>
      {problem && (
        <p className="alert guest__alert" role="alert">
          {MESSAGES[problem]}
        </p>
      )}
      {problem !== "expired" && (
        <button className="btn btn--primary guest__btn" onClick={() => void start()} disabled={busy} aria-busy={busy}>
          {busy ? (
            <>
              <span className="btn__spinner" aria-hidden="true" />
              {state.label}
            </>
          ) : problem ? (
            "Try again"
          ) : (
            "Start riding"
          )}
        </button>
      )}
    </GuestCard>
  );
}
