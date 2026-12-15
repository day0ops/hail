import type { ReactNode } from "react";
import { BrandMark } from "./BrandMark";

/**
 * Full-area card for guest entry points (/join and the ended session): the
 * Hail brand, a label and headline, then the page's copy and actions.
 */
export function GuestCard({ label, title, children }: { label: string; title: string; children: ReactNode }) {
  return (
    <div className="guest">
      <section className="guest__card" aria-labelledby="guest-title">
        <div className="guest__brand">
          <BrandMark size={40} />
          <span>Hail</span>
        </div>
        <p className="label">{label}</p>
        <h1 className="headline guest__title" id="guest-title">
          {title}
        </h1>
        {children}
      </section>
    </div>
  );
}
