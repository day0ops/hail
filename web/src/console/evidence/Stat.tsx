import type { ReactNode } from "react";

interface StatProps {
  label: string;
  value: ReactNode;
  tone?: "bad" | "ok";
  /** Says what the tone means; also adds the tone's icon. */
  note?: string;
  wide?: boolean;
}

/** One labelled number in a grid of them. */
export function Stat({ label, value, tone, note, wide = false }: StatProps) {
  return (
    <div className={wide ? "stat stat--wide" : "stat"}>
      <dt>{label}</dt>
      <dd className={tone ? `stat__value stat__value--${tone}` : "stat__value"}>
        {value}
        {note && (
          <>
            <ToneIcon ok={tone === "ok"} />
            <span className="sr-only"> ({note})</span>
          </>
        )}
      </dd>
    </div>
  );
}

function ToneIcon({ ok }: { ok: boolean }) {
  return (
    <svg width="14" height="14" viewBox="0 0 14 14" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d={ok ? "M2.5 7.5 5.5 10.5 11.5 4" : "M7 1.8 13 12H1zM7 5.8v2.6M7 10.2v.01"} />
    </svg>
  );
}
