/** Thin progress bar for a trip leg. */
export function Progress({ fraction, label }: { fraction: number; label: string }) {
  const pct = Math.round(Math.min(1, Math.max(0, fraction)) * 100);
  return (
    <div className="progress" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={pct}>
      <span className="progress__fill" style={{ transform: `scaleX(${pct / 100})` }} />
    </div>
  );
}
