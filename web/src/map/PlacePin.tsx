import { Marker } from "maplibre-gl";
import { useEffect, useRef } from "react";
import type { LngLat } from "./interpolate";
import { useMap } from "./MapView";

interface PlacePinProps {
  position: LngLat;
  kind: "pickup" | "dropoff";
  /** Short chip next to the pin, such as "Pickup · 2 min". */
  chip?: string;
  /** Pulsing rings while a driver is being found. */
  searching?: boolean;
}

/** Pickup (accent dot) or drop-off (dark square) marker, styled by .pin in styles.css. */
export function PlacePin({ position, kind, chip, searching = false }: PlacePinProps) {
  const map = useMap();
  const markerRef = useRef<Marker | null>(null);
  const chipRef = useRef<HTMLSpanElement | null>(null);
  const { lng, lat } = position;

  useEffect(() => {
    if (!map) return;
    const el = document.createElement("div");
    el.className = `pin pin--${kind}`;
    el.setAttribute("aria-hidden", "true");
    const mark = document.createElement("span");
    mark.className = "pin__mark";
    const label = document.createElement("span");
    label.className = "pin__chip";
    el.append(mark, label);
    chipRef.current = label;
    const marker = new Marker({ element: el, anchor: "center" }).setLngLat([lng, lat]).addTo(map);
    markerRef.current = marker;
    return () => {
      marker.remove();
      markerRef.current = null;
      chipRef.current = null;
    };
    // Position, chip and searching are applied in place below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [map, kind]);

  useEffect(() => {
    markerRef.current?.setLngLat([lng, lat]);
  }, [map, kind, lng, lat]);

  useEffect(() => {
    const label = chipRef.current;
    if (!label) return;
    label.textContent = chip ?? "";
    label.hidden = !chip;
  }, [map, kind, chip]);

  useEffect(() => {
    markerRef.current?.getElement().classList.toggle("pin--searching", searching);
  }, [map, kind, searching]);

  return null;
}

// Pin radius 12 + its drop shadow 6 + origin dot radius 7 (with ring) + a 4 px gap,
// so the dot shows only when it clears the pin's visible edge.
const ORIGIN_MIN_PX = 12 + 6 + 7 + 4;

/**
 * Small dot at the exact point the rider chose, shown when the pin itself
 * (`pin`) sits on the road where the route starts or ends. Hidden at zooms
 * where the two would overlap.
 */
export function PlaceOrigin({ position, pin, kind }: { position: LngLat; pin: LngLat; kind: PlacePinProps["kind"] }) {
  const map = useMap();
  const markerRef = useRef<Marker | null>(null);
  const { lng, lat } = position;

  useEffect(() => {
    if (!map) return;
    const el = document.createElement("div");
    el.className = `pin-origin pin-origin--${kind}`;
    el.setAttribute("aria-hidden", "true");
    const marker = new Marker({ element: el, anchor: "center" }).setLngLat([lng, lat]).addTo(map);
    markerRef.current = marker;
    return () => {
      marker.remove();
      markerRef.current = null;
    };
    // Position is applied in place below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [map, kind]);

  useEffect(() => {
    const marker = markerRef.current;
    if (!map || !marker) return;
    marker.setLngLat([lng, lat]);
    const update = () => {
      const a = map.project([lng, lat]);
      const b = map.project([pin.lng, pin.lat]);
      marker.getElement().hidden = Math.hypot(a.x - b.x, a.y - b.y) < ORIGIN_MIN_PX;
    };
    update();
    map.on("zoom", update);
    return () => {
      map.off("zoom", update);
    };
  }, [map, kind, lng, lat, pin.lng, pin.lat]);

  return null;
}
