import { useState } from "react";
import { AvatarMenu } from "../components/AvatarMenu";
import { BrandMark } from "../components/BrandMark";
import { useTheme, type Theme } from "../theme/ThemeProvider";
import { JoinOverlay } from "./JoinOverlay";
import { PreflightPill } from "./PreflightPill";
import { EndSessionDialog } from "./session/EndSessionDialog";
import { ResetDialog } from "./session/ResetDialog";
import { useConsoleQueries } from "./useConsoleQueries";

const LINKS = [
  { to: "/ride", label: "Ride" },
  { to: "/trips", label: "Trips" },
] as const;

/** One decimal below 10, so a slow stream does not read as 0. */
function formatRate(perSecond: number): string {
  const tenths = Math.round(perSecond * 10) / 10;
  return tenths < 10 ? tenths.toFixed(1) : String(Math.round(perSecond));
}

function ThemeSeg({ theme, setTheme }: { theme: Theme; setTheme: (t: Theme) => void }) {
  return (
    <div className="console__seg" role="group" aria-label="Theme">
      {(["night", "soft"] as const).map((t) => (
        <button
          key={t}
          type="button"
          className={t === theme ? "console__seg-btn console__seg-btn--on" : "console__seg-btn"}
          aria-pressed={t === theme}
          onClick={() => setTheme(t)}
        >
          {t === "night" ? "Night" : "Soft"}
        </button>
      ))}
    </div>
  );
}

/**
 * The presenter console's top bar: brand, live counters (from the console's
 * evidence poll), the preflight pill, the "Join the ride" QR overlay, the
 * session controls, the theme toggle and the account menu, which is the way
 * back to the rider app. onReset runs once the demo has been reset, by either
 * session control.
 */
export function ConsoleTopBar({ onReset }: { onReset: () => void }) {
  const { theme, setTheme } = useTheme();
  const { evidence, joinCode } = useConsoleQueries();
  const [dialog, setDialog] = useState<"join" | "reset" | "end-session" | null>(null);
  const close = () => setDialog(null);

  // After a failed poll the last answer may be long out of date.
  const counters = evidence.isSuccess ? evidence.data.counters : undefined;
  const join = joinCode.isSuccess ? joinCode.data : undefined;

  return (
    <header className="console__nav">
      <span className="console__brand">
        <BrandMark className="console__mark" />
        Hail
      </span>
      <div className="console__counters">
        <div className="console__counter">
          Active trips <b>{counters ? counters.activeTrips : "-"}</b>
        </div>
        <div className="console__counter">
          Drivers <b>{counters ? counters.drivers : "-"}</b>
        </div>
        <div className="console__counter">
          Events/s <b>{counters ? formatRate(counters.eventsPerSecond) : "-"}</b>
        </div>
        <div className="console__counter">
          Guests <b>{join ? join.guests : "-"}</b>
          <small>/ {join ? join.cap : "-"}</small>
        </div>
      </div>
      <div className="console__spacer" />
      <PreflightPill />
      <button type="button" className="console__nbtn console__nbtn--primary" onClick={() => setDialog("join")}>
        Join the ride
      </button>
      <div className="console__vsep" />
      <button type="button" className="console__nbtn" onClick={() => setDialog("reset")}>
        Reset
      </button>
      <button type="button" className="console__nbtn console__nbtn--danger" onClick={() => setDialog("end-session")}>
        End session
      </button>
      <div className="console__vsep" />
      <ThemeSeg theme={theme} setTheme={setTheme} />
      <AvatarMenu links={LINKS} />
      {dialog === "join" && <JoinOverlay onClose={close} />}
      {dialog === "reset" && <ResetDialog onClose={close} onReset={onReset} />}
      {dialog === "end-session" && <EndSessionDialog onClose={close} onReset={onReset} />}
    </header>
  );
}
