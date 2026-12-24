/** A rate's samples, oldest first; null where it was not known. */
export type Samples = (number | null)[];

const WIDTH = 100;
const HEIGHT = 26;
/** Keeps the line inside the box at both ends of the scale. */
const INSET = 2;
/** The scale's least top, so a quiet demo's changes by one do not look like spikes. */
const MIN_TOP = 5;

/** Each unbroken run of samples as its own line, on a scale from 0. A lone sample is a dot. */
function path(samples: Samples): string {
  const top = Math.max(MIN_TOP, ...samples.map((v) => v ?? 0));
  const last = Math.max(1, samples.length - 1);
  let d = "";
  let drawing = false;
  samples.forEach((v, i) => {
    if (v !== null) {
      const x = ((i / last) * WIDTH).toFixed(1);
      const y = (HEIGHT - INSET - (v / top) * (HEIGHT - 2 * INSET)).toFixed(1);
      const lone = !drawing && (samples[i + 1] ?? null) === null;
      d += `${drawing ? "L" : "M"}${x} ${y}${lone ? "h0" : ""}`;
    }
    drawing = v !== null;
  });
  return d;
}

/** A small line of a rate's recent samples, evenly spaced in time, with gaps where it was not known. */
export function Sparkline({ samples, tone, label }: { samples: Samples; tone: "accent" | "muted"; label: string }) {
  return (
    <svg className={`spark spark--${tone}`} viewBox={`0 0 ${WIDTH} ${HEIGHT}`} preserveAspectRatio="none" role="img" aria-label={label}>
      <path d={path(samples)} />
    </svg>
  );
}
