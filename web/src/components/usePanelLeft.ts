import { useEffect, useState } from "react";

/** Right edge of the floating desktop panel, which the map keeps clear of; 0 without a panel. */
export function usePanelLeft(panel: HTMLElement | null): number {
  const [left, setLeft] = useState(0);
  useEffect(() => {
    if (!panel) return;
    const measure = () => setLeft(Math.round(panel.offsetLeft + panel.offsetWidth));
    const ro = new ResizeObserver(measure);
    ro.observe(panel);
    measure();
    return () => ro.disconnect();
  }, [panel]);
  return left;
}
