import { useEffect, useRef } from "react";
import type { LngLat } from "./interpolate";
import { useFitSuspended, useMap } from "./MapView";

/**
 * Calls onLeave when position drifts out of the padded viewport (the part
 * not covered by overlays), so the caller can re-frame. Ignored while the
 * camera is moving, so a re-frame in flight is not interrupted, and while
 * fits are suspended, since a re-frame would be skipped anyway.
 */
export function KeepInView({ position, onLeave }: { position: LngLat; onLeave: () => void }) {
  const map = useMap();
  const fitSuspended = useFitSuspended();
  const leaveRef = useRef(onLeave);
  const { lng, lat } = position;

  useEffect(() => {
    leaveRef.current = onLeave;
  }, [onLeave]);

  useEffect(() => {
    if (!map || map.isMoving() || fitSuspended()) return;
    const p = map.project([lng, lat]);
    const { top = 0, right = 0, bottom = 0, left = 0 } = map.getPadding();
    const { clientWidth: w, clientHeight: h } = map.getContainer();
    // Half the fit margin of slack, so the car re-frames before it touches an edge.
    const slack = 32;
    const inside =
      p.x >= left - slack && p.x <= w - right + slack && p.y >= top - slack && p.y <= h - bottom + slack;
    if (!inside) leaveRef.current();
  }, [map, fitSuspended, lng, lat]);

  return null;
}
