import type { ReactNode } from "react";

/** Full-area status message, with a spinner while busy and optional actions below it. */
export function Splash({ message, busy, children }: { message: string; busy?: boolean; children?: ReactNode }) {
  return (
    <div className="splash" role="status">
      <div className="splash__inner">
        {busy && <div className="spinner" aria-hidden="true" />}
        <span>{message}</span>
        {children}
      </div>
    </div>
  );
}
