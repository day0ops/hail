import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";

export type NoticeTone = "ok" | "warn" | "danger";

export interface Notice {
  tone: NoticeTone;
  title: string;
  detail?: string;
}

type ShowNotice = (notice: Notice) => void;

/** How long a success stays on screen. */
const OK_MS = 4_000;

const ConsoleNoticeContext = createContext<ShowNotice | null>(null);

/**
 * Renders the console grid's children and, over them, the latest notice
 * top-centre of the map area: a success for 4 s, anything else until it is
 * dismissed, since a presenter facing the room would miss it. Wraps the
 * whole grid (not just the top bar) so panes nested in the rail or the strip
 * can call useConsoleNotice().
 */
export function ConsoleNoticeProvider({ children }: { children: ReactNode }) {
  const [notice, setNotice] = useState<Notice | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  const show = useCallback<ShowNotice>((next) => {
    clearTimeout(timer.current);
    setNotice(next);
    if (next.tone === "ok") timer.current = setTimeout(() => setNotice(null), OK_MS);
  }, []);

  useEffect(() => () => clearTimeout(timer.current), []);

  return (
    <ConsoleNoticeContext.Provider value={show}>
      {children}
      {notice && (
        <div className={`console__notice console__notice--${notice.tone}`} role="status">
          <i className="console__notice-dot" aria-hidden="true" />
          <b>{notice.title}</b>
          {notice.detail && <span>{notice.detail}</span>}
          {notice.tone !== "ok" && (
            <button type="button" className="console__notice-dismiss" aria-label="Dismiss" onClick={() => setNotice(null)}>
              <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" aria-hidden="true">
                <path d="M2.5 2.5l7 7M9.5 2.5l-7 7" />
              </svg>
            </button>
          )}
        </div>
      )}
    </ConsoleNoticeContext.Provider>
  );
}

/** Shows a notice top-centre of the map area; throws outside ConsoleNoticeProvider. */
export function useConsoleNotice(): ShowNotice {
  const ctx = useContext(ConsoleNoticeContext);
  if (!ctx) throw new Error("useConsoleNotice must be used inside ConsoleNoticeProvider");
  return ctx;
}
