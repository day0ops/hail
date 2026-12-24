import "maplibre-gl/dist/maplibre-gl.css";
import workerUrl from "maplibre-gl/dist/maplibre-gl-worker.mjs?url";
import { LngLatBounds, Map as MapLibreMap, setWorkerUrl, type LngLat, type PaddingOptions } from "maplibre-gl";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import { loadDetailTiles } from "./detailTiles";
import type { LngLat as Point } from "./interpolate";
import { buildSoftStyle, TILE_SOURCE } from "./style";

// Vite does not emit MapLibre's separate worker file on its own; hash and serve it as an asset.
setWorkerUrl(workerUrl);

/** Centre of the San Francisco service area. */
export const SF_CENTER: [number, number] = [-122.4194, 37.7749];

const MapContext = createContext<MapLibreMap | null>(null);

/** Returns the map once its style has loaded, or null before that. Only valid under MapView. */
export function useMap(): MapLibreMap | null {
  return useContext(MapContext);
}

const FitSuspendedContext = createContext<() => boolean>(() => false);

/**
 * Returns a getter that is true while the overlays leave too little map to
 * frame anything (a phone sheet at full), so fits are skipped until they shrink.
 */
export function useFitSuspended(): () => boolean {
  return useContext(FitSuspendedContext);
}

/** Points the camera should frame; it moves again whenever key changes. */
export interface MapFit {
  key: string;
  points: Point[];
  maxZoom?: number;
}

/** Room between framed points and the map edges or overlays; fits a pin chip above or beside its pin. */
const FIT_MARGIN = 64;

function cameraPadding(bottom: number, left: number): Required<PaddingOptions> {
  return { top: FIT_MARGIN, right: FIT_MARGIN, bottom: bottom + FIT_MARGIN, left: left + FIT_MARGIN };
}

/** False when the insets leave too little canvas to frame anything, such as a phone sheet at full. */
function roomToFit(map: MapLibreMap, pad: Required<PaddingOptions>): boolean {
  const { clientWidth: w, clientHeight: h } = map.getContainer();
  return pad.left + pad.right < w && pad.top + pad.bottom < h;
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
  /** What the map first shows, instead of the city centre: [south-west, north-east] corners, and pixels around them. */
  opening?: { bounds: [[number, number], [number, number]]; padding: number };
  /** Draw every road a car can be on from city zoom; read once, when the map is created. */
  allDrivableRoads?: boolean;
  /** Map layers and markers such as CarMarker and RouteLine. */
  children?: ReactNode;
}

/**
 * Full-bleed MapLibre map on the light Soft style, centred on San Francisco.
 * It is not bounded: riders can pan and zoom freely, and out-of-area picks are
 * rejected server-side. Tiles, glyphs and sprites all come from the same origin.
 */
export function MapView({ padding, fit, onMapClick, opening, allDrivableRoads, children }: MapViewProps) {
  const [map, setMap] = useState<MapLibreMap | null>(null);
  const clickRef = useRef(onMapClick);
  const initialPadding = useRef(cameraPadding(padding?.bottom ?? 0, padding?.left ?? 0));
  const initialView = useRef({ opening, allDrivableRoads });
  const fitRef = useRef(fit);
  const bottom = padding?.bottom ?? 0;
  const left = padding?.left ?? 0;
  const insets = useRef({ bottom, left });
  // A layout effect, so children's effects in the same commit already see the new insets.
  useLayoutEffect(() => {
    insets.current = { bottom, left };
  }, [bottom, left]);
  const isFitSuspended = useCallback(
    () => !!map && !roomToFit(map, cameraPadding(insets.current.bottom, insets.current.left)),
    [map],
  );

  useEffect(() => {
    clickRef.current = onMapClick;
    fitRef.current = fit;
  }, [onMapClick, fit]);

  const attach = useCallback((el: HTMLDivElement | null) => {
    if (!el) return;
    const { opening, allDrivableRoads } = initialView.current;
    const instance = new MapLibreMap({
      container: el,
      style: buildSoftStyle(window.location.origin, { allDrivableRoads }),
      ...(opening
        ? { bounds: opening.bounds, fitBoundsOptions: { padding: opening.padding } }
        : { center: SF_CENTER, zoom: 12 }),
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
    if (allDrivableRoads) instance.once("style.load", () => loadDetailTiles(instance, TILE_SOURCE));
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
    // A full phone sheet, or insets briefly exceeding the canvas mid-resize,
    // leave no room to frame; skip until they shrink, which re-runs this.
    if (!roomToFit(map, pad)) return;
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
      <FitSuspendedContext.Provider value={isFitSuspended}>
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
      </FitSuspendedContext.Provider>
    </MapContext.Provider>
  );
}
