import type { GeoJSONSource, Map as MapLibreMap } from "maplibre-gl";
import { useEffect, useRef } from "react";
import { useMap } from "../../map/MapView";
import type { Theme } from "../../theme/ThemeProvider";
import { loadCarImages } from "./carImages";
import { FLEET_SOURCE, fleetLayers } from "./fleetLayers";
import { FleetMotion, type FleetFrame, type FleetView } from "./fleetMotion";

/** Shortest time between writes to the map, about 30 a second. */
const WRITE_MS = 33;

interface FleetScene {
  update: (view: FleetView) => void;
  setTheme: (theme: Theme) => void;
  stop: () => void;
}

/** Adds the fleet's sources and layers to the map and runs its one animation loop until stopped. */
function startScene(map: MapLibreMap, initialTheme: Theme): FleetScene {
  const motion = new FleetMotion();
  let theme = initialTheme;
  let raf = 0;
  let written = -Infinity;
  let changed = true;
  let stopped = false;
  let images: string[] = [];

  const write = (key: keyof FleetFrame, frame: FleetFrame) => {
    void (map.getSource(FLEET_SOURCE[key]) as GeoJSONSource | undefined)?.setData(frame[key]);
  };

  const step = (now: number) => {
    raf = requestAnimationFrame(step);
    if (now - written < WRITE_MS) return;
    // The first write past settledAt draws the final poses.
    if (!changed && written >= motion.settledAt) return;
    const frame = motion.frame(now);
    write("cars", frame);
    write("legs", frame);
    write("points", frame);
    written = now;
    changed = false;
  };

  for (const source of Object.values(FLEET_SOURCE)) {
    map.addSource(source, { type: "geojson", data: { type: "FeatureCollection", features: [] } });
  }

  void loadCarImages().then((loaded) => {
    if (stopped) return;
    for (const [id, image, pixelRatio] of loaded) map.addImage(id, image, { pixelRatio });
    images = loaded.map(([id]) => id);
    for (const { layer, before } of fleetLayers(theme)) map.addLayer(layer, before);
    raf = requestAnimationFrame(step);
  });

  const halt = () => {
    stopped = true;
    cancelAnimationFrame(raf);
  };
  map.on("remove", halt);

  return {
    update: (view) => {
      motion.update(view, performance.now());
      changed = true;
    },
    setTheme: (next) => {
      theme = next;
      for (const { layer } of fleetLayers(next)) {
        if (!map.getLayer(layer.id)) continue;
        for (const [key, value] of Object.entries(layer.paint ?? {})) map.setPaintProperty(layer.id, key as Parameters<MapLibreMap["setPaintProperty"]>[1], value as never);
        if (layer.type === "symbol") map.setLayoutProperty(layer.id, "icon-image", layer.layout?.["icon-image"]);
      }
    },
    stop: () => {
      halt();
      map.off("remove", halt);
      if (!map.getStyle()) return;
      for (const { layer } of fleetLayers(theme)) if (map.getLayer(layer.id)) map.removeLayer(layer.id);
      for (const source of Object.values(FLEET_SOURCE)) map.removeSource(source);
      for (const image of images) map.removeImage(image);
    },
  };
}

/** Draws the fleet on the surrounding MapView and animates it outside React, so no frame re-renders a component. */
export function useFleetAnimation({ trips, drivers, legs, snapshots }: FleetView, theme: Theme): void {
  const map = useMap();
  const sceneRef = useRef<FleetScene | null>(null);

  useEffect(() => {
    if (!map) return;
    const scene = startScene(map, theme);
    sceneRef.current = scene;
    return () => {
      scene.stop();
      sceneRef.current = null;
    };
    // Theme changes are applied in place below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [map]);

  useEffect(() => {
    sceneRef.current?.setTheme(theme);
  }, [map, theme]);

  useEffect(() => {
    sceneRef.current?.update({ trips, drivers, legs, snapshots });
  }, [map, trips, drivers, legs, snapshots]);
}
