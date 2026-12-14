import "maplibre-gl/dist/maplibre-gl.css";
import workerUrl from "maplibre-gl/dist/maplibre-gl-worker.mjs?url";
import { Map as MapLibreMap, setWorkerUrl, type LngLat } from "maplibre-gl";
import { createContext, useCallback, useContext, useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { buildSoftStyle } from "./style";

// Vite does not emit MapLibre's separate worker file on its own; hash and serve it as an asset.
setWorkerUrl(workerUrl);

/** Centre of the San Francisco service area. */
export const SF_CENTER: [number, number] = [-122.4194, 37.7749];

const MapContext = createContext<MapLibreMap | null>(null);

/** Returns the map once its style has loaded, or null before that. Only valid under MapView. */
export function useMap(): MapLibreMap | null {
  return useContext(MapContext);
}

interface MapViewProps {
  /** Space covered by overlays; the map centre stays in the visible remainder. */
  padding?: { bottom?: number };
  onMapClick?: (lngLat: LngLat) => void;
  /** Map layers and markers such as CarMarker and RouteLine. */
  children?: ReactNode;
}

/**
 * Full-bleed MapLibre map on the light Soft style, centred on San Francisco.
 * It is not bounded: riders can pan and zoom freely, and out-of-area picks are
 * rejected server-side. Tiles, glyphs and sprites all come from the same origin.
 */
export function MapView({ padding, onMapClick, children }: MapViewProps) {
  const [map, setMap] = useState<MapLibreMap | null>(null);
  const clickRef = useRef(onMapClick);
  const initialBottom = useRef(padding?.bottom ?? 0);

  useEffect(() => {
    clickRef.current = onMapClick;
  }, [onMapClick]);

  const attach = useCallback((el: HTMLDivElement | null) => {
    if (!el) return;
    const instance = new MapLibreMap({
      container: el,
      style: buildSoftStyle(window.location.origin),
      center: SF_CENTER,
      zoom: 12,
      minZoom: 1.5,
      maxZoom: 19,
      attributionControl: false,
      dragRotate: false,
      pitchWithRotate: false,
      touchPitch: false,
    });
    instance.setPadding({ top: 0, left: 0, right: 0, bottom: initialBottom.current });
    instance.touchZoomRotate.disableRotation();
    instance.on("click", (e) => clickRef.current?.(e.lngLat));
    let disposed = false;
    instance.once("load", () => {
      if (!disposed) setMap(instance);
    });
    return () => {
      disposed = true;
      setMap(null);
      instance.remove();
    };
  }, []);

  const bottom = padding?.bottom;
  useEffect(() => {
    map?.easeTo({ padding: { top: 0, left: 0, right: 0, bottom: bottom ?? 0 }, duration: 250 });
  }, [map, bottom]);

  return (
    <MapContext.Provider value={map}>
      <div className="map" style={{ "--map-pad-bottom": `${bottom ?? 0}px` } as CSSProperties}>
        <div ref={attach} className="map__canvas" />
        <p className="map__attribution">
          <a href="https://www.openstreetmap.org/copyright" target="_blank" rel="noreferrer">
            © OpenStreetMap
          </a>{" "}
          contributors,{" "}
          <a href="https://openmaptiles.org/" target="_blank" rel="noreferrer">
            © OpenMapTiles
          </a>
          ,{" "}
          <a href="https://openfreemap.org/" target="_blank" rel="noreferrer">
            OpenFreeMap
          </a>
        </p>
        {children}
      </div>
    </MapContext.Provider>
  );
}
