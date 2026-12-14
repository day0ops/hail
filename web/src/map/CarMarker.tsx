import { Marker } from "maplibre-gl";
import { useEffect, useRef } from "react";
import carSvg from "./car.svg?raw";
import { animateTo, type LngLat, type Pose } from "./interpolate";
import { useMap } from "./MapView";

export type CarStatus = "idle" | "enroute" | "ontrip";

interface CarMarkerProps {
  position: LngLat;
  /** Degrees clockwise from north. */
  heading: number;
  status: CarStatus;
  /** Body colour while enroute or ontrip. */
  accent: string;
  /** Milliseconds to glide to each new position; match the update interval. */
  glideMs?: number;
}

const IDLE_COLOR = "#8d8a84";

/**
 * Top-down car that rotates with the map and glides between position updates.
 * Idle cars are grey; enroute and ontrip cars use the accent colour.
 */
export function CarMarker({ position, heading, status, accent, glideMs = 1000 }: CarMarkerProps) {
  const map = useMap();
  const markerRef = useRef<Marker | null>(null);
  const poseRef = useRef<Pose>({ ...position, heading });
  const cancelRef = useRef<(() => void) | null>(null);
  const color = status === "idle" ? IDLE_COLOR : accent;
  const { lng, lat } = position;

  useEffect(() => {
    if (!map) return;
    const el = document.createElement("div");
    el.className = "car-marker";
    el.innerHTML = carSvg;
    const pose = poseRef.current;
    const marker = new Marker({
      element: el,
      rotationAlignment: "map",
      pitchAlignment: "map",
    })
      .setLngLat([pose.lng, pose.lat])
      .setRotation(pose.heading)
      .addTo(map);
    markerRef.current = marker;
    return () => {
      cancelRef.current?.();
      marker.remove();
      markerRef.current = null;
    };
  }, [map]);

  useEffect(() => {
    const marker = markerRef.current;
    if (marker) marker.getElement().style.color = color;
  }, [map, color]);

  useEffect(() => {
    const marker = markerRef.current;
    if (!marker) return;
    cancelRef.current?.();
    cancelRef.current = animateTo(poseRef.current, { lng, lat, heading }, glideMs, (pose) => {
      poseRef.current = pose;
      marker.setLngLat([pose.lng, pose.lat]).setRotation(pose.heading);
    });
  }, [map, lng, lat, heading, glideMs]);

  return null;
}
