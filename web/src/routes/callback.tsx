import { createFileRoute, useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useAuth } from "../auth/AuthProvider";
import { Splash } from "../components/Splash";

export const Route = createFileRoute("/callback")({
  component: Callback,
});

function Callback() {
  const { status, completeLogin } = useAuth();
  const navigate = useNavigate();
  const [failed, setFailed] = useState(false);
  const started = useRef(false);

  useEffect(() => {
    if (status === "loading" || status === "error" || started.current) return;
    started.current = true;
    completeLogin()
      .then((returnTo) => navigate({ to: returnTo, replace: true }))
      .catch((err: unknown) => {
        console.error("auth: callback failed", err);
        setFailed(true);
      });
  }, [status, completeLogin, navigate]);

  if (failed || status === "error") {
    return (
      <Splash message="Sign-in did not complete.">
        <a className="splash__btn" href="/">
          Start over
        </a>
      </Splash>
    );
  }
  return <Splash message="Signing you in" busy />;
}
