import type { LineString } from "geojson";
import type { GeoJSONSource } from "maplibre-gl";
import { useEffect } from "react";
import { useMap } from "./MapView";
import { ROUTE_BEFORE_LAYER } from "./style";

interface RouteLineProps {
  geometry: LineString;
  accent: string;
}

const SOURCE = "route";
const GLOW = "route-glow";
const CASING = "route-casing";
const LINE = "route-line";

/** Route polyline with a glow and a dark casing so it reads on the light map, drawn below the labels. */
export function RouteLine({ geometry, accent }: RouteLineProps) {
  const map = useMap();

  useEffect(() => {
    if (!map) return;
    map.addSource(SOURCE, { type: "geojson", data: geometry });
    map.addLayer(
      {
        id: GLOW,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": accent, "line-width": 14, "line-opacity": 0.22, "line-blur": 6 },
      },
      ROUTE_BEFORE_LAYER,
    );
    map.addLayer(
      {
        id: CASING,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": "#14171c", "line-width": 8.5, "line-opacity": 0.9 },
      },
      ROUTE_BEFORE_LAYER,
    );
    map.addLayer(
      {
        id: LINE,
        type: "line",
        source: SOURCE,
        layout: { "line-cap": "round", "line-join": "round" },
        paint: { "line-color": accent, "line-width": 5 },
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
    // geometry and accent updates are applied in place by the effects below.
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

  return null;
}
