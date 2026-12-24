import { useEffect, useState } from "react";
import { useRunningStep } from "../rail/useScenarioActions";

/** A spinner with the seconds since it was mounted, and what the run is waiting for. */
export function SessionProgress() {
  const [start] = useState(() => performance.now());
  const [seconds, setSeconds] = useState(0);
  const step = useRunningStep();

  useEffect(() => {
    const timer = setInterval(() => setSeconds(Math.floor((performance.now() - start) / 1000)), 200);
    return () => clearInterval(timer);
  }, [start]);

  return (
    <div className="session__body session__body--running">
      <span className="spinner" aria-hidden="true" />
      <span role="status">{step ? `Waiting for ${step.title} to finish its step` : "Keeps running if this page is closed"}</span>
      <span role="timer" className="session__elapsed">
        {seconds} s
      </span>
    </div>
  );
}
