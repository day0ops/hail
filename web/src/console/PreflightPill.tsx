import { useEffect, useId, useRef, useState } from "react";
import { useBrowserPreflight } from "./useBrowserPreflight";
import { useConsoleQueries } from "./useConsoleQueries";

/** How many checks useBrowserPreflight returns once all have finished. */
const BROWSER_CHECKS = 2;

/**
 * "Preflight ok" only while the latest server poll and the browser's own checks
 * all pass; a danger pill naming how many failed, which opens a popover listing
 * each failing check's name and detail; and a neutral pill while there is no
 * current result.
 */
export function PreflightPill() {
  const { preflight } = useConsoleQueries();
  const browser = useBrowserPreflight();
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);
  const popoverId = useId();

  useEffect(() => {
    if (!open) return;
    const onPointer = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  // A failed poll keeps the previous report, which no longer says anything about now.
  if (!preflight.isSuccess || browser.length < BROWSER_CHECKS) {
    return (
      <span className="console__pill">
        <i className="console__dot console__dot--unknown" aria-hidden="true" />
        {preflight.isError ? "Preflight unavailable" : "Checking preflight"}
      </span>
    );
  }
  const failing = [...preflight.data.checks, ...browser].filter((check) => !check.ok);
  if (failing.length === 0) {
    return (
      <span className="console__pill">
        <i className="console__dot" aria-hidden="true" />
        Preflight ok
      </span>
    );
  }

  return (
    <div className="console__menu-wrap" ref={wrapRef}>
      <button
        type="button"
        className="console__pill console__pill--danger"
        aria-expanded={open}
        aria-controls={open ? popoverId : undefined}
        onClick={() => setOpen((o) => !o)}
      >
        Preflight: {failing.length} failing
      </button>
      {open && (
        <div id={popoverId} className="console__popover" role="region" aria-label="Failing preflight checks">
          {failing.map((check) => (
            <div key={check.name} className="console__popover-item">
              <b>{check.name}</b>
              <p>{check.detail}</p>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
