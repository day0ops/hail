import { useState } from "react";
import { useAuth } from "../auth/AuthProvider";
import { PresenterOnly } from "../ops/PresenterOnly";
import { ConsoleNoticeProvider } from "./ConsoleNotice";
import { ConsoleTopBar } from "./ConsoleTopBar";
import { ConsoleMap } from "./map/ConsoleMap";
import { ScenarioRail } from "./rail/ScenarioRail";
import { EventStrip } from "./strip/EventStrip";

/**
 * The presenter console at /ops: a top bar over a grid with `map`, `rail`
 * and `strip` slots (.console__grid in console.css). A signed-in user without
 * the ops role sees PresenterOnly instead, so the console's data-fetching
 * components, and their ops-only API requests, never mount.
 */
export function ConsolePage() {
  const { user } = useAuth();
  return user?.roles.includes("ops") ? <Console /> : <PresenterOnly />;
}

function Console() {
  const [resets, setResets] = useState(0);
  return (
    <div className="console__grid">
      <ConsoleNoticeProvider>
        <ConsoleTopBar onReset={() => setResets((n) => n + 1)} />
        <ConsoleMap />
        {/* A new rail per reset: what it remembers of each scenario is from before it. */}
        <ScenarioRail key={resets} />
        <EventStrip />
      </ConsoleNoticeProvider>
    </div>
  );
}
