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
  return (
    <div className="console__grid">
      <ConsoleNoticeProvider>
        <ConsoleTopBar />
        <ConsoleMap />
        <ScenarioRail />
        <EventStrip />
      </ConsoleNoticeProvider>
    </div>
  );
}
