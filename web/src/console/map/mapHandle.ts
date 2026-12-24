import type { Map as MapLibreMap } from "maplibre-gl";

declare global {
  interface Window {
    /** Set by the e2e suite before the page loads, to be given the map. */
    __hailExposeMap?: boolean;
    __hailConsoleMap?: MapLibreMap;
  }
}

/**
 * Gives the e2e suite the map, since the cars are drawn on a canvas it cannot
 * read. Does nothing on a page that did not ask. Returns the clean-up.
 */
export function exposeMap(map: MapLibreMap): (() => void) | undefined {
  if (!window.__hailExposeMap) return;
  window.__hailConsoleMap = map;
  return () => {
    delete window.__hailConsoleMap;
  };
}
