import { Marker } from "maplibre-gl";
import { useEffect, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useMap } from "../../map/MapView";
import { formatCountdown, legProgress } from "../../ride/countdown";
import { STILL_SEARCHING_MS } from "../../ride/MatchingPanel";
import type { DriverPosition, TripView } from "../../ride/types";
import { guestCode, pickupPoint } from "./fleetMotion";
import { tripDriver, tripPhase } from "./tripPhase";
import type { TripLegs } from "./useTripLegs";

/** Clears the rider pin (radius 9 and a 3 px ring) with a small gap. */
const ABOVE_PIN_PX = 20;

/** Least space between a stack and the top of the map. */
const TOP_MARGIN_PX = 8;

/** Most labels a stack shows. */
const MAX_LABELS = 5;

interface GuestLabelsProps {
  trips: ReadonlyMap<string, TripView>;
  drivers: ReadonlyMap<string, DriverPosition>;
  legs: ReadonlyMap<string, TripLegs>;
}

/** A guest who has not been picked up yet. */
interface WaitingGuest {
  trip: TripView;
  driver?: DriverPosition;
  phase: "searching" | "enroute";
}

/** The waiting guests by pickup, oldest request first in each. */
function waitingByPickup(trips: GuestLabelsProps["trips"], drivers: GuestLabelsProps["drivers"]): Map<string, WaitingGuest[]> {
  const stacks = new Map<string, WaitingGuest[]>();
  for (const trip of trips.values()) {
    if (!trip.guest) continue;
    const driver = tripDriver(trip, drivers);
    const phase = tripPhase(trip, driver);
    if (phase !== "searching" && phase !== "enroute") continue;
    // By the booked place, to about 10 m: the point drawn moves to the road once the approach loads.
    const key = `${trip.pickup.lng.toFixed(4)},${trip.pickup.lat.toFixed(4)}`;
    const stack = stacks.get(key);
    if (stack) stack.push({ trip, driver, phase });
    else stacks.set(key, [{ trip, driver, phase }]);
  }
  for (const stack of stacks.values()) stack.sort((a, b) => requestedMs(a.trip) - requestedMs(b.trip) || a.trip.id.localeCompare(b.trip.id));
  return stacks;
}

function requestedMs({ requestedAt }: TripView): number {
  return requestedAt ? Date.parse(requestedAt) : 0;
}

/**
 * A label above the pin of every guest still waiting: how long the search has
 * run, or how far off the driver is. Guests who share a pickup are stacked
 * upwards from the oldest request, and those past MAX_LABELS are counted on top.
 */
export function GuestLabels({ trips, drivers, legs }: GuestLabelsProps) {
  return [...waitingByPickup(trips, drivers)].map(([key, stack]) => {
    // Trips from one place share its road end, so any approach that has loaded places the whole stack.
    const { trip: placed } = stack.find(({ trip }) => legs.get(trip.id)?.approach) ?? stack[0]!;
    const [lng, lat] = pickupPoint(placed, legs.get(placed.id));
    return (
      <PinStack key={key} lng={lng!} lat={lat!}>
        {stack.slice(0, MAX_LABELS).map(({ trip, driver, phase }) => (
          <div key={trip.id} className="console__guest">
            <b>Guest {guestCode(trip)}</b>
            {" · "}
            {phase === "searching" ? (
              <SearchStatus requestedAt={trip.requestedAt} />
            ) : (
              <DriverStatus trip={trip} driver={driver} approach={legs.get(trip.id)?.approach?.coordinates ?? null} />
            )}
          </div>
        ))}
        {stack.length > MAX_LABELS && <div className="console__guest">+{stack.length - MAX_LABELS} more waiting</div>}
      </PinStack>
    );
  });
}

function PinStack({ lng, lat, children }: { lng: number; lat: number; children: ReactNode }) {
  const map = useMap();
  const [element] = useState(() => {
    const el = document.createElement("div");
    el.className = "console__guests";
    return el;
  });
  const [marker] = useState(() => new Marker({ element, anchor: "bottom" }));

  useEffect(() => {
    marker.setLngLat([lng, lat]);
  }, [marker, lng, lat]);

  useEffect(() => {
    if (!map) return;
    marker.addTo(map);
    return () => {
      marker.remove();
    };
  }, [map, marker]);

  // Runs on every render, since the stack's height changes with its labels.
  useEffect(() => {
    if (!map) return;
    const place = () => {
      // The default pickup is near the top of the opening view, too close for a full stack. A pin above the map takes its stack along.
      const pinY = Math.max(0, map.project([lng, lat]).y);
      const y = Math.max(-ABOVE_PIN_PX, element.offsetHeight + TOP_MARGIN_PX - pinY);
      // Setting an offset also rounds the marker to whole pixels, which makes it stutter while the map moves.
      if (y !== marker.getOffset().y) marker.setOffset([0, y]);
    };
    place();
    map.on("move", place);
    return () => {
      map.off("move", place);
    };
  });

  return createPortal(children, element);
}

function SearchStatus({ requestedAt }: { requestedAt?: string }) {
  const [now, setNow] = useState(() => Date.now());
  const [since] = useState(() => (requestedAt ? Date.parse(requestedAt) : now));
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, []);
  const elapsed = Math.max(0, now - since);
  if (elapsed >= STILL_SEARCHING_MS) return <span className="console__guest-status console__guest-status--late">still searching</span>;
  return <span className="console__guest-status">searching {Math.floor(elapsed / 1000)} s</span>;
}

interface DriverStatusProps {
  trip: TripView;
  driver?: DriverPosition;
  approach: number[][] | null;
}

function DriverStatus({ trip, driver, approach }: DriverStatusProps) {
  const { seconds } = legProgress(driver, trip.pickup, approach, "pickup");
  // A stopped car has no pace to count down by; its last countdown stands in rather than flickering.
  const [last, setLast] = useState(seconds);
  if (seconds !== undefined && seconds !== last) setLast(seconds);
  let text = "driver on the way";
  if (trip.state === "DriverArrived") text = "driver arrived";
  else if (last !== undefined) text = `driver ${formatCountdown(last)} away`;
  return <span className="console__guest-status">{text}</span>;
}
