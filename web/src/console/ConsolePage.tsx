import { useAuth } from "../auth/AuthProvider";
import { PresenterOnly } from "../ops/PresenterOnly";
import { ConsoleNoticeProvider } from "./ConsoleNotice";
import { ConsoleTopBar } from "./ConsoleTopBar";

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
        <div className="console__map" data-slot="map" />
        <aside className="console__rail" data-slot="rail" />
        <div className="console__strip" data-slot="strip" />
      </ConsoleNoticeProvider>
    </div>
  );
}
