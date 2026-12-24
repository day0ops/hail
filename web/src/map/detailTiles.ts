import type { Map as MapLibreMap, Source, Tile } from "maplibre-gl";

/** The first tile zoom with every drivable road: minor roads start at 12, service roads at 13. */
const ALL_ROADS_ZOOM = 13;
const MAX_EXTRA_ZOOM = 2;
const TILE_PX = 512;

/** How many zooms deeper than usual to load tiles at a map zoom, so they hold every drivable road. */
export function extraTileZoom(zoom: number): number {
  return Math.min(MAX_EXTRA_ZOOM, Math.max(0, ALL_ROADS_ZOOM - Math.floor(zoom)));
}

/**
 * Makes a vector source load finer tiles while the map is zoomed out.
 * MapLibre has no option for this: it picks the tile zoom from the source's
 * tileSize, so a smaller size asks for deeper tiles. Each tile then gets its
 * true size back, since line widths are scaled by it.
 */
export function loadDetailTiles(map: MapLibreMap, sourceId: string): void {
  const source = map.getSource(sourceId) as Source;
  const loadTile = source.loadTile.bind(source);
  Object.defineProperty(source, "tileSize", { get: () => TILE_PX / 2 ** extraTileZoom(map.getZoom()), set: () => {} });
  source.loadTile = (tile: Tile) => {
    tile.tileSize = TILE_PX * tile.tileID.overscaleFactor();
    return loadTile(tile);
  };
}
