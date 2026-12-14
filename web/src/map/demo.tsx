import { LngLatBounds } from "maplibre-gl";
import { useEffect, useState } from "react";
import { useTheme } from "../theme/ThemeProvider";
import { CarMarker } from "./CarMarker";
import { fetchRoute, type Route } from "./route";
import { useMap } from "./MapView";
import { RouteLine } from "./RouteLine";

const FERRY_BUILDING = { lng: -122.3937, lat: 37.7955 };
const DOLORES_PARK = { lng: -122.4261, lat: 37.7596 };

function bearing(a: [number, number], b: [number, number]): number {
  const dLng = ((b[0] - a[0]) * Math.PI) / 180;
  const lat1 = (a[1] * Math.PI) / 180;
  const lat2 = (b[1] * Math.PI) / 180;
  const y = Math.sin(dLng) * Math.cos(lat2);
  const x = Math.cos(lat1) * Math.sin(lat2) - Math.sin(lat1) * Math.cos(lat2) * Math.cos(dLng);
  return ((Math.atan2(y, x) * 180) / Math.PI + 360) % 360;
}

/**
 * Dev-only fixture behind /ride?demo=1: a real OSRM route with a car driving
 * along it, to exercise CarMarker and RouteLine before booking is wired up.
 */
export default function DemoOverlay() {
  const { theme } = useTheme();
  const map = useMap();
  const accent = theme === "night" ? "#c6ff3d" : "#5b4cf0";
  const [route, setRoute] = useState<Route | null>(null);
  const [step, setStep] = useState(0);

  useEffect(() => {
    let live = true;
    fetchRoute(FERRY_BUILDING, DOLORES_PARK).then(
      (r) => live && setRoute(r),
      (err: unknown) => console.error("demo route", err),
    );
    return () => {
      live = false;
    };
  }, []);

  const coords = route?.geometry.coordinates;
  useEffect(() => {
    if (!map || !coords) return;
    const bounds = new LngLatBounds();
    for (const c of coords) bounds.extend(c as [number, number]);
    // Keep the route clear of the floating card (left on desktop, bottom on mobile).
    const wide = window.innerWidth > 520;
    map.fitBounds(bounds, {
      padding: { top: 70, right: 70, bottom: wide ? 70 : 190, left: wide ? 410 : 50 },
      duration: 0,
    });
  }, [map, coords]);

  const len = coords?.length ?? 0;
  useEffect(() => {
    if (len < 2) return;
    const id = setInterval(() => setStep((s) => Math.min(s + 1, len - 1)), 1000);
    return () => clearInterval(id);
  }, [len]);

  if (!route || !coords) return null;
  const here = coords[step] as [number, number];
  // At the final vertex keep the heading of the last segment instead of snapping to north.
  const atEnd = step >= len - 1;
  const from = (atEnd ? coords[Math.max(step - 1, 0)] : here) as [number, number];
  const to = (atEnd ? here : coords[step + 1]) as [number, number];
  return (
    <>
      <RouteLine geometry={route.geometry} accent={accent} />
      <CarMarker
        position={{ lng: here[0], lat: here[1] }}
        heading={bearing(from, to)}
        status="enroute"
        accent={accent}
      />
    </>
  );
}
