import { useEffect, type ReactNode } from "react";
import { Splash } from "../components/Splash";
import { useAuth } from "./AuthProvider";

/** Renders children for a signed-in rider; otherwise sends them to Keycloak and back. */
export function RequireAuth({ children }: { children: ReactNode }) {
  const { status, login } = useAuth();

  useEffect(() => {
    if (status === "anonymous") void login();
  }, [status, login]);

  if (status === "authenticated") return children;
  if (status === "error") {
    return (
      <Splash message="Hail could not reach sign-in.">
        <button className="splash__btn" onClick={() => window.location.reload()}>
          Try again
        </button>
      </Splash>
    );
  }
  return <Splash message={status === "anonymous" ? "Taking you to sign in" : "Loading"} busy />;
}
