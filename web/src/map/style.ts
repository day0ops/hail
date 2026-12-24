import type { ExpressionSpecification, FilterSpecification, LayerSpecification, StyleSpecification } from "maplibre-gl";

/** Layer that RouteLine draws beneath, so routes sit under road names. */
export const ROUTE_BEFORE_LAYER = "road-name";

/** The style's one vector tile source. */
export const TILE_SOURCE = "openmaptiles";

// Font stacks must match tiles.warm.fonts in deploy/chart/values.yaml, the
// only stacks the tiles proxy has glyphs cached for.
const REGULAR = ["Noto Sans Regular"];
/** The font stack for text that stands out. */
export const BOLD = ["Noto Sans Bold"];
const ITALIC = ["Noto Sans Italic"];

// Continent labels are omitted on purpose: their names are raw multi-value strings.
// Soft app theme (web/src/theme/tokens.css) pushed toward a calm basemap.
const C = {
  land: "#f1ece3",
  landuse: "#ece6db",
  park: "#dfe8d1",
  wood: "#d8e3c9",
  sand: "#f2e9d2",
  water: "#c9dde6",
  waterLine: "#b6cfdb",
  building: "#e6dfd2",
  buildingEdge: "#d9d0bf",
  roadMinor: "#fffdf9",
  roadMinorCase: "#d6cdbb",
  roadMain: "#ffffff",
  roadMainCase: "#d5cbb8",
  roadHighway: "#f9deb0",
  roadHighwayCase: "#e0b877",
  rail: "#cdc4b3",
  boundary: "#b9ad98",
  text: "#5a5448",
  textStrong: "#3a362d",
  textWater: "#6d93a8",
  textPark: "#7b8f68",
  halo: "#f6f2ea",
};

// English first (name:en, or name_en on transportation_name), then Latin script, then local name.
const NAME: ExpressionSpecification = [
  "coalesce",
  ["get", "name:en"],
  ["get", "name_en"],
  ["get", "name:latin"],
  ["get", "name"],
];

// Some features carry raw multi-value names such as "América del Sur;América do Sul".
const SINGLE_NAME: ExpressionSpecification = ["!", ["in", ";", ["to-string", NAME]]];

// The park layer also carries class "historic" districts that blanket whole neighbourhoods.
const GREEN_PARK: ExpressionSpecification = ["in", ["get", "class"], ["literal", ["park", "nature_reserve", "protected_area"]]];

const zoomFill = (...stops: [number, number][]): ExpressionSpecification => [
  "interpolate",
  ["exponential", 1.4],
  ["zoom"],
  ...stops.flat(),
];

type RoadGroup = {
  id: string;
  classes: string[];
  fill: string;
  casing: string;
  minzoom: number;
  width: [number, number][];
  casingExtra: number;
};

const ROAD_GROUPS: RoadGroup[] = [
  {
    id: "service",
    classes: ["service", "track", "path", "pedestrian"],
    fill: C.roadMinor,
    casing: C.roadMinorCase,
    minzoom: 14,
    width: [
      [14, 0.8],
      [18, 6],
    ],
    casingExtra: 0.8,
  },
  {
    id: "minor",
    classes: ["minor"],
    fill: C.roadMinor,
    casing: C.roadMinorCase,
    minzoom: 12,
    width: [
      [12, 0.6],
      [14, 2],
      [18, 14],
    ],
    casingExtra: 1,
  },
  {
    id: "tertiary",
    classes: ["tertiary"],
    fill: C.roadMain,
    casing: C.roadMainCase,
    minzoom: 11,
    width: [
      [11, 0.8],
      [14, 3],
      [18, 20],
    ],
    casingExtra: 1.2,
  },
  {
    id: "secondary",
    classes: ["secondary"],
    fill: C.roadMain,
    casing: C.roadMainCase,
    minzoom: 9,
    width: [
      [9, 0.8],
      [14, 4],
      [18, 24],
    ],
    casingExtra: 1.4,
  },
  {
    id: "primary",
    classes: ["primary"],
    fill: C.roadMain,
    casing: C.roadMainCase,
    minzoom: 7,
    width: [
      [7, 0.8],
      [14, 5],
      [18, 28],
    ],
    casingExtra: 1.6,
  },
  {
    id: "trunk",
    classes: ["trunk"],
    fill: C.roadHighway,
    casing: C.roadHighwayCase,
    minzoom: 5,
    width: [
      [5, 0.7],
      [14, 5.5],
      [18, 30],
    ],
    casingExtra: 1.6,
  },
  {
    id: "motorway",
    classes: ["motorway"],
    fill: C.roadHighway,
    casing: C.roadHighwayCase,
    minzoom: 4,
    width: [
      [4, 0.6],
      [14, 6],
      [18, 32],
    ],
    casingExtra: 1.8,
  },
];

// The drivable part of "service" alone: tracks and paths stay at street zoom.
const DRIVABLE_SERVICE: RoadGroup = {
  id: "drivable-service",
  classes: ["service"],
  fill: C.roadMinor,
  casing: C.roadMinorCase,
  minzoom: 10,
  width: [
    [10, 0.4],
    [14, 1.2],
    [18, 8],
  ],
  casingExtra: 0.8,
};

function roadGroups(allDrivableRoads: boolean): RoadGroup[] {
  if (!allDrivableRoads) return ROAD_GROUPS;
  return ROAD_GROUPS.flatMap((g) => {
    if (g.id === "service") return [g, DRIVABLE_SERVICE];
    return g.id === "minor" ? [{ ...g, minzoom: 10 }] : [g];
  });
}

function roadFilter(classes: string[]): FilterSpecification {
  return ["all", ["==", ["geometry-type"], "LineString"], ["in", ["get", "class"], ["literal", classes]]];
}

function roadLayers(groups: RoadGroup[]): LayerSpecification[] {
  const casings = groups.map(
    (g): LayerSpecification => ({
      id: `road-${g.id}-casing`,
      type: "line",
      source: "openmaptiles",
      "source-layer": "transportation",
      minzoom: g.minzoom,
      filter: roadFilter(g.classes),
      layout: { "line-cap": "butt", "line-join": "round" },
      paint: {
        "line-color": g.casing,
        "line-width": zoomFill(...g.width.map(([z, w]): [number, number] => [z, w + g.casingExtra])),
      },
    }),
  );
  const fills = groups.map(
    (g): LayerSpecification => ({
      id: `road-${g.id}`,
      type: "line",
      source: "openmaptiles",
      "source-layer": "transportation",
      minzoom: g.minzoom,
      filter: roadFilter(g.classes),
      layout: { "line-cap": "round", "line-join": "round" },
      paint: { "line-color": g.fill, "line-width": zoomFill(...g.width) },
    }),
  );
  // All casings first so a major road's fill covers a minor road's casing at junctions.
  return [...casings, ...fills];
}

function placeLayer(
  id: string,
  classes: string[],
  minzoom: number,
  maxzoom: number,
  size: [number, number][],
  bold = false,
): LayerSpecification {
  return {
    id,
    type: "symbol",
    source: "openmaptiles",
    "source-layer": "place",
    minzoom,
    maxzoom,
    filter: ["all", SINGLE_NAME, ["in", ["get", "class"], ["literal", classes]]],
    layout: {
      "text-field": NAME,
      "text-font": bold ? BOLD : REGULAR,
      "text-size": zoomFill(...size),
      "text-max-width": 8,
      "text-padding": 4,
      "symbol-sort-key": ["coalesce", ["get", "rank"], 99],
    },
    paint: {
      "text-color": bold ? C.textStrong : C.text,
      "text-halo-color": C.halo,
      "text-halo-width": 1.4,
      "text-halo-blur": 0.4,
    },
  };
}

/** Style variations between the rider app and the console. */
export interface SoftStyleOptions {
  /** Draw every road a car can be snapped to from city zoom on, so no car looks parked off-street. */
  allDrivableRoads?: boolean;
}

/**
 * Builds the light "Soft" MapLibre style for the OpenMapTiles schema served by
 * the tiles proxy at origin. The vector source uses the proxy's TileJSON, which
 * already rewrites tile URLs to the proxy; glyphs and sprite resolve there too.
 */
export function buildSoftStyle(origin: string, opts: SoftStyleOptions = {}): StyleSpecification {
  const base = origin.replace(/\/+$/, "");
  return {
    version: 8,
    name: "Hail Soft",
    glyphs: `${base}/tiles/fonts/{fontstack}/{range}.pbf`,
    sprite: `${base}/tiles/sprites/ofm_f384/ofm`,
    sources: {
      openmaptiles: {
        type: "vector",
        url: `${base}/tiles/planet.json`,
      },
    },
    layers: [
      { id: "background", type: "background", paint: { "background-color": C.land } },
      {
        id: "landuse",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "landuse",
        filter: ["in", ["get", "class"], ["literal", ["residential", "suburb", "neighbourhood", "commercial", "industrial", "retail"]]],
        paint: { "fill-color": C.landuse, "fill-opacity": ["interpolate", ["linear"], ["zoom"], 8, 0, 11, 1] },
      },
      {
        id: "landcover-wood",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "landcover",
        filter: ["==", ["get", "class"], "wood"],
        paint: { "fill-color": C.wood, "fill-opacity": 0.7 },
      },
      {
        id: "landcover-grass",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "landcover",
        filter: ["==", ["get", "class"], "grass"],
        paint: { "fill-color": C.park, "fill-opacity": 0.8 },
      },
      {
        id: "landcover-sand",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "landcover",
        filter: ["==", ["get", "class"], "sand"],
        paint: { "fill-color": C.sand },
      },
      {
        id: "landuse-green",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "landuse",
        filter: ["in", ["get", "class"], ["literal", ["cemetery", "playground", "pitch", "stadium", "school", "university", "hospital"]]],
        minzoom: 12,
        paint: {
          "fill-color": ["match", ["get", "class"], ["cemetery", "pitch", "playground"], C.park, C.landuse],
        },
      },
      {
        id: "park",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "park",
        filter: GREEN_PARK,
        paint: { "fill-color": C.park },
      },
      {
        id: "water",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "water",
        filter: ["!=", ["get", "brunnel"], "tunnel"],
        paint: { "fill-color": C.water },
      },
      {
        id: "waterway",
        type: "line",
        source: "openmaptiles",
        "source-layer": "waterway",
        minzoom: 9,
        paint: {
          "line-color": C.waterLine,
          "line-width": zoomFill([9, 0.5], [14, 1.5], [18, 6]),
        },
      },
      {
        id: "aeroway-area",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "aeroway",
        minzoom: 10,
        filter: ["==", ["geometry-type"], "Polygon"],
        paint: { "fill-color": C.landuse },
      },
      {
        id: "aeroway-runway",
        type: "line",
        source: "openmaptiles",
        "source-layer": "aeroway",
        minzoom: 10,
        filter: ["all", ["==", ["geometry-type"], "LineString"], ["==", ["get", "class"], "runway"]],
        paint: { "line-color": C.roadMainCase, "line-width": zoomFill([10, 1], [14, 6], [18, 30]) },
      },
      {
        id: "building",
        type: "fill",
        source: "openmaptiles",
        "source-layer": "building",
        minzoom: 14,
        paint: {
          "fill-color": C.building,
          "fill-outline-color": C.buildingEdge,
          "fill-opacity": ["interpolate", ["linear"], ["zoom"], 14, 0, 15, 1],
        },
      },
      {
        id: "rail",
        type: "line",
        source: "openmaptiles",
        "source-layer": "transportation",
        minzoom: 11,
        filter: ["all", ["==", ["get", "class"], "rail"], ["!=", ["get", "brunnel"], "tunnel"]],
        paint: { "line-color": C.rail, "line-width": zoomFill([11, 0.5], [16, 1.6]) },
      },
      ...roadLayers(roadGroups(opts.allDrivableRoads ?? false)),
      {
        id: "boundary-state",
        type: "line",
        source: "openmaptiles",
        "source-layer": "boundary",
        minzoom: 4,
        filter: ["all", ["==", ["get", "admin_level"], 4], ["!=", ["get", "maritime"], 1]],
        paint: {
          "line-color": C.boundary,
          "line-opacity": 0.6,
          "line-width": zoomFill([4, 0.5], [10, 1.2]),
          "line-dasharray": [3, 2],
        },
      },
      {
        id: "boundary-country",
        type: "line",
        source: "openmaptiles",
        "source-layer": "boundary",
        filter: ["all", ["==", ["get", "admin_level"], 2], ["!=", ["get", "maritime"], 1]],
        paint: { "line-color": C.boundary, "line-width": zoomFill([0, 0.6], [8, 1.4], [14, 2]) },
      },
      {
        id: "road-name",
        type: "symbol",
        source: "openmaptiles",
        "source-layer": "transportation_name",
        minzoom: 13,
        filter: ["all", SINGLE_NAME, ["in", ["get", "class"], ["literal", ["motorway", "trunk", "primary", "secondary", "tertiary", "minor"]]]],
        layout: {
          "symbol-placement": "line",
          "text-field": NAME,
          "text-font": REGULAR,
          "text-size": zoomFill([13, 10], [18, 13]),
          "text-letter-spacing": 0.02,
          "text-padding": 8,
          "text-max-angle": 30,
        },
        paint: { "text-color": C.text, "text-halo-color": C.roadMain, "text-halo-width": 1.6 },
      },
      {
        id: "water-name",
        type: "symbol",
        source: "openmaptiles",
        "source-layer": "water_name",
        // The finer tiles name every cove and channel, which crowds the city view.
        ...(opts.allDrivableRoads && { minzoom: 13 }),
        filter: SINGLE_NAME,
        layout: {
          "text-field": NAME,
          "text-font": ITALIC,
          "text-size": zoomFill([2, 10], [10, 12], [16, 14]),
          "text-max-width": 6,
          "text-letter-spacing": 0.1,
        },
        paint: { "text-color": C.textWater, "text-halo-color": C.water, "text-halo-width": 1.2 },
      },
      {
        id: "park-name",
        type: "symbol",
        source: "openmaptiles",
        "source-layer": "park",
        minzoom: 13,
        filter: ["all", GREEN_PARK, SINGLE_NAME],
        layout: {
          "text-field": NAME,
          "text-font": ITALIC,
          "text-size": zoomFill([13, 10], [17, 13]),
          "text-max-width": 7,
        },
        paint: { "text-color": C.textPark, "text-halo-color": C.park, "text-halo-width": 1.2 },
      },
      placeLayer("place-neighbourhood", ["neighbourhood", "quarter"], 14, 24, [[14, 10], [17, 12]]),
      placeLayer("place-suburb", ["suburb"], 12, 24, [[12, 10], [15, 13]]),
      placeLayer("place-village", ["village", "hamlet", "isolated_dwelling"], 10, 24, [[10, 10], [14, 13]]),
      // City and town names say nothing at street zoom, and their halos would hide route ends and pins.
      placeLayer("place-town", ["town"], 8, 12, [[8, 11], [12, 14]], true),
      placeLayer("place-city", ["city"], 4, 12, [[4, 11], [10, 15]], true),
      placeLayer("place-state", ["state", "province"], 4, 8, [[4, 10], [7, 12]]),
      placeLayer("place-country", ["country"], 1, 7, [[1, 11], [5, 15]], true),
    ],
  };
}
