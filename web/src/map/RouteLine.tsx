import type { LineString } from "geojson";
import type { GeoJSONSource } from "maplibre-gl";
import { useEffect } from "react";
import { useMap } from "./MapView";
import { ROUTE_BEFORE_LAYER } from "./style";

interface RouteLineProps {
  geometry: LineString;
  accent: string;
  /** A route that was planned but never driven: dashed and faded, without the glow. */
  muted?: boolean;
}

const SOURCE = "route";
const GLOW = "route-glow";
const CASING = "route-casing";
const LINE = "route-line";

/** Paint that differs between a driven and a muted route; everything else is shared. */
function variant(muted: boolean) {
  return muted
    ? { glowOpacity: 0, casingOpacity: 0.3, lineOpacity: 0.85, dash: [1.6, 1.4] }
    : { glowOpacity: 0.22, casingOpacity: 0.9, lineOpacity: 1, dash: undefined };
}

/** Route polyline with a glow and a dark casing so it reads on the light map, drawn below the labels. */
export function RouteLine({ geometry, accent, muted = false }: RouteLineProps) {
  const map = useMap();

  useEffect(() => {
    if (!map) return;
    const v = variant(muted);
    map.addSource(SOURCE, { type: "geojson", data: geometry });
    map.addLayer(
      {
        id: GLOW,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": accent, "line-width": 14, "line-opacity": v.glowOpacity, "line-blur": 6 },
      },
      ROUTE_BEFORE_LAYER,
    );
    map.addLayer(
      {
        id: CASING,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": "#14171c", "line-width": 8.5, "line-opacity": v.casingOpacity },
      },
      ROUTE_BEFORE_LAYER,
    );
    map.addLayer(
      {
        id: LINE,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": accent, "line-width": 5, "line-opacity": v.lineOpacity, ...(v.dash && { "line-dasharray": v.dash }) },
      },
      ROUTE_BEFORE_LAYER,
    );
    return () => {
      if (!map.getStyle()) return;
      map.removeLayer(LINE);
      map.removeLayer(CASING);
      map.removeLayer(GLOW);
      map.removeSource(SOURCE);
    };
    // geometry, accent and muted updates are applied in place by the effects below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [map]);

  useEffect(() => {
    (map?.getSource(SOURCE) as GeoJSONSource | undefined)?.setData(geometry);
  }, [map, geometry]);

  useEffect(() => {
    if (!map?.getLayer(LINE)) return;
    map.setPaintProperty(LINE, "line-color", accent);
    map.setPaintProperty(GLOW, "line-color", accent);
  }, [map, accent]);

  useEffect(() => {
    if (!map?.getLayer(LINE)) return;
    const v = variant(muted);
    map.setPaintProperty(GLOW, "line-opacity", v.glowOpacity);
    map.setPaintProperty(CASING, "line-opacity", v.casingOpacity);
    map.setPaintProperty(LINE, "line-opacity", v.lineOpacity);
    map.setPaintProperty(LINE, "line-dasharray", v.dash);
  }, [map, muted]);

  return null;
}
