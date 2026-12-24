import type {
  CircleLayerSpecification,
  ExpressionSpecification,
  FilterSpecification,
  LineLayerSpecification,
  SymbolLayerSpecification,
} from "maplibre-gl";
import { BOLD, ROUTE_BEFORE_LAYER } from "../../map/style";
import { ACCENT, GUEST, type Theme } from "../../theme/ThemeProvider";
import { CAR_IMAGE } from "./carImages";
import type { CarKind, FleetFrame, TripProps } from "./fleetMotion";

/** GeoJSON source per FleetFrame collection. */
export const FLEET_SOURCE: Record<keyof FleetFrame, string> = { cars: "fleet-cars", legs: "fleet-legs", points: "fleet-points" };

const DARK = "#14171c";

/** Night's lime disappears on white roads without a dark edge; Soft's violet needs none, as in the mockups. */
const CASING_OPACITY: Record<Theme, number> = { night: 0.55, soft: 0 };

const OPACITY: ExpressionSpecification = ["get", "opacity"];

const isKind = (kind: TripProps["kind"]): ExpressionSpecification => ["==", ["get", "kind"], kind];

const forRider = (guest: string, simulator: string): ExpressionSpecification => ["case", ["get", "guest"], guest, simulator];

/** Where trips share a road or a place, the guest's is on top. */
const GUEST_ON_TOP: ExpressionSpecification = ["case", ["get", "guest"], 1, 0];

const carImage = (theme: Theme): ExpressionSpecification => {
  const byKind: Record<CarKind, string> = { idle: CAR_IMAGE.idle, sim: CAR_IMAGE[theme], guest: CAR_IMAGE.guest };
  return ["match", ["get", "kind"], "guest", byKind.guest, "sim", byKind.sim, byKind.idle];
};

type FleetLayer = LineLayerSpecification | CircleLayerSpecification | SymbolLayerSpecification;

/** A layer and the one it is inserted under; without `before` it goes on top. */
export interface PlacedLayer {
  layer: FleetLayer;
  before?: string;
}

function line(id: string, filter: FilterSpecification, paint: LineLayerSpecification["paint"]): PlacedLayer {
  return {
    layer: {
      id,
      type: "line",
      source: FLEET_SOURCE.legs,
      filter,
      layout: { "line-cap": "round", "line-join": "round", "line-sort-key": GUEST_ON_TOP },
      paint,
    },
    before: ROUTE_BEFORE_LAYER,
  };
}

function circle(id: string, kind: TripProps["kind"], paint: CircleLayerSpecification["paint"]): CircleLayerSpecification {
  return { id, type: "circle", source: FLEET_SOURCE.points, filter: isKind(kind), layout: { "circle-sort-key": GUEST_ON_TOP }, paint };
}

/** The fleet's layers in a theme, bottom to top. */
export function fleetLayers(theme: Theme): PlacedLayer[] {
  const color = forRider(GUEST, ACCENT[theme]);
  return [
    // Pink dots read on a white road by themselves, and a casing would join them into a band.
    line("fleet-leg-casing", ["any", isKind("ontrip"), ["all", isKind("approach"), ["!", ["get", "guest"]]]], {
      "line-color": DARK,
      "line-width": 6,
      "line-opacity": ["*", CASING_OPACITY[theme], OPACITY],
    }),
    line("fleet-leg-ontrip", isKind("ontrip"), { "line-color": color, "line-width": 4, "line-opacity": OPACITY }),
    line("fleet-leg-preview", isKind("preview"), { "line-color": color, "line-width": 4, "line-opacity": ["*", 0.35, OPACITY] }),
    line("fleet-leg-approach", isKind("approach"), {
      "line-color": color,
      "line-width": 4,
      "line-opacity": OPACITY,
      "line-dasharray": [0.1, 2],
    }),
    {
      layer: circle("fleet-dropoff", "dropoff", {
        "circle-radius": 5,
        "circle-color": "#ffffff",
        "circle-stroke-width": 4,
        // A lime ring around white would not read on the light map.
        "circle-stroke-color": forRider(GUEST, theme === "night" ? DARK : ACCENT.soft),
        "circle-opacity": OPACITY,
        "circle-stroke-opacity": OPACITY,
      }),
      before: ROUTE_BEFORE_LAYER,
    },
    {
      layer: circle("fleet-halo", "halo", {
        "circle-radius": 24,
        "circle-color": color,
        "circle-opacity": ["*", 0.16, OPACITY],
      }),
      before: ROUTE_BEFORE_LAYER,
    },
    {
      layer: circle("fleet-rider", "rider", {
        "circle-radius": 9,
        "circle-color": color,
        "circle-stroke-width": 3,
        "circle-stroke-color": "#ffffff",
        "circle-opacity": OPACITY,
        "circle-stroke-opacity": OPACITY,
      }),
    },
    {
      layer: {
        id: "fleet-cars",
        type: "symbol",
        source: FLEET_SOURCE.cars,
        layout: {
          "icon-image": carImage(theme),
          "icon-size": ["interpolate", ["linear"], ["zoom"], 12, 0.5, 15, 0.7],
          "icon-rotate": ["get", "heading"],
          "icon-rotation-alignment": "map",
          "icon-allow-overlap": true,
          "icon-ignore-placement": true,
          "text-field": ["get", "code"],
          "text-font": BOLD,
          "text-size": 12,
          // Below the car whichever way it faces, clear of the labels above a pickup.
          "text-anchor": "top",
          "text-offset": [0, 1.2],
          "text-allow-overlap": true,
          "text-ignore-placement": true,
          // Where cars overlap, the audience's own car is on top, then the busy ones.
          "symbol-sort-key": ["match", ["get", "kind"], "guest", 2, "sim", 1, 0],
        },
        // The map is light in both themes, so the code is dark in both.
        paint: { "text-color": DARK, "text-halo-color": "#ffffff", "text-halo-width": 2 },
      },
    },
  ];
}
