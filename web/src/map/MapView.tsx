import "maplibre-gl/dist/maplibre-gl.css";
import workerUrl from "maplibre-gl/dist/maplibre-gl-worker.mjs?url";
import { LngLatBounds, Map as MapLibreMap, setWorkerUrl, type LngLat, type PaddingOptions } from "maplibre-gl";
import { createContext, useCallback, useContext, useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";
import type { LngLat as Point } from "./interpolate";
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

/** Points the camera should frame; it moves again whenever key changes. */
export interface MapFit {
  key: string;
  points: Point[];
  maxZoom?: number;
}

/** Room between framed points and the map edges or overlays; fits a pin chip above or beside its pin. */
const FIT_MARGIN = 64;

function cameraPadding(bottom: number, left: number): PaddingOptions {
  return { top: FIT_MARGIN, right: FIT_MARGIN, bottom: bottom + FIT_MARGIN, left: left + FIT_MARGIN };
}

function prefersReducedMotion(): boolean {
  return window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
}

interface MapViewProps {
  /** Space covered by overlays; the map centre and every fit stay in the visible remainder. */
  padding?: { bottom?: number; left?: number };
  /** What to frame. Re-applied when the key or the padding changes. */
  fit?: MapFit | null;
  onMapClick?: (lngLat: LngLat) => void;
  /** Map layers and markers such as CarMarker and RouteLine. */
  children?: ReactNode;
}

/**
 * Full-bleed MapLibre map on the light Soft style, centred on San Francisco.
 * It is not bounded: riders can pan and zoom freely, and out-of-area picks are
 * rejected server-side. Tiles, glyphs and sprites all come from the same origin.
 */
export function MapView({ padding, fit, onMapClick, children }: MapViewProps) {
  const [map, setMap] = useState<MapLibreMap | null>(null);
  const clickRef = useRef(onMapClick);
  const initialPadding = useRef(cameraPadding(padding?.bottom ?? 0, padding?.left ?? 0));
  const fitRef = useRef(fit);

  useEffect(() => {
    clickRef.current = onMapClick;
    fitRef.current = fit;
  }, [onMapClick, fit]);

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
    instance.setPadding(initialPadding.current);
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

  const bottom = padding?.bottom ?? 0;
  const left = padding?.left ?? 0;
  const fitKey = fit?.key;
  useEffect(() => {
    if (!map) return;
    // Insets can change in the same frame as the viewport, before MapLibre's own
    // resize observer runs; sync its size so the camera math uses the new canvas.
    map.resize();
    const pad = cameraPadding(bottom, left);
    const points = fitRef.current?.points ?? [];
    const duration = prefersReducedMotion() ? 0 : 700;
    if (points.length === 0) {
      map.easeTo({ padding: pad, duration: prefersReducedMotion() ? 0 : 250 });
      return;
    }
    // Mid-resize the overlay insets can briefly exceed the canvas; skip until they settle.
    const { clientWidth: w, clientHeight: h } = map.getContainer();
    if (pad.left! + pad.right! >= w || pad.top! + pad.bottom! >= h) return;
    const bounds = new LngLatBounds();
    for (const p of points) bounds.extend([p.lng, p.lat]);
    // absolutePadding moves padding and camera in one animation, so a panel
    // resize and a new fit never fight over the camera.
    map.fitBounds(bounds, {
      padding: pad,
      absolutePadding: true,
      linear: true,
      maxZoom: fitRef.current?.maxZoom ?? 16,
      duration,
    });
  }, [map, bottom, left, fitKey]);

  return (
    <MapContext.Provider value={map}>
      <div className="map" style={{ "--map-pad-bottom": `${bottom}px` } as CSSProperties}>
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
