import { Link } from "@tanstack/react-router";
import { GuestCard } from "../components/GuestCard";
import * as guestSession from "./guestSession";

/** Shown in place of the app once the server ends a guest's session; rejoins with the last code. */
export function GuestEnded() {
  const code = guestSession.load()?.code;
  return (
    <GuestCard label="Guest session" title="Your guest session has ended">
      <p className="subtle guest__copy">Guest sessions end when the demo wraps up or after a few hours.</p>
      <Link className="btn btn--primary guest__btn" to="/join" search={code ? { code } : {}}>
        Join again
      </Link>
    </GuestCard>
  );
}
