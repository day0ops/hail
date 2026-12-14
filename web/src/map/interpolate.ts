export interface LngLat {
  lng: number;
  lat: number;
}

export interface Pose extends LngLat {
  heading: number;
}

const clamp01 = (t: number) => Math.min(1, Math.max(0, t));

/** Normalizes degrees to [0, 360). */
export function normalizeHeading(deg: number): number {
  return ((deg % 360) + 360) % 360;
}

/** Interpolates headings along the shortest arc, so 350 to 10 passes through 0. */
export function lerpHeading(from: number, to: number, t: number): number {
  const delta = ((normalizeHeading(to) - normalizeHeading(from) + 540) % 360) - 180;
  return normalizeHeading(from + delta * clamp01(t));
}

/** Linear position and shortest-arc heading blend; t is clamped to [0, 1]. */
export function interpolate(prev: Pose, next: Pose, t: number): Pose {
  const k = clamp01(t);
  return {
    lng: prev.lng + (next.lng - prev.lng) * k,
    lat: prev.lat + (next.lat - prev.lat) * k,
    heading: lerpHeading(prev.heading, next.heading, k),
  };
}

/**
 * Animates from one pose to another over durationMs with requestAnimationFrame,
 * calling onFrame for every frame including the final one. Returns a cancel function.
 */
export function animateTo(
  prev: Pose,
  next: Pose,
  durationMs: number,
  onFrame: (pose: Pose) => void,
): () => void {
  const start = performance.now();
  let raf = 0;
  const step = (now: number) => {
    const t = durationMs > 0 ? (now - start) / durationMs : 1;
    onFrame(interpolate(prev, next, t));
    if (t < 1) raf = requestAnimationFrame(step);
  };
  raf = requestAnimationFrame(step);
  return () => cancelAnimationFrame(raf);
}
