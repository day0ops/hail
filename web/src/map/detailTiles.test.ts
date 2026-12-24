import type { Map as MapLibreMap, Tile } from "maplibre-gl";
import { describe, expect, it, vi } from "vitest";
import { extraTileZoom, loadDetailTiles } from "./detailTiles";

describe("extraTileZoom", () => {
  it.each([
    [9.5, 2],
    [11.4, 2],
    [12, 1],
    [12.9, 1],
    [13, 0],
    [16, 0],
  ])("at zoom %d is %d", (zoom, extra) => {
    expect(extraTileZoom(zoom)).toBe(extra);
  });
});

describe("loadDetailTiles", () => {
  it("asks for deeper tiles while zoomed out, and gives each tile its true size back", () => {
    let zoom = 11.4;
    const loadTile = vi.fn();
    const source = { tileSize: 512, loadTile };
    loadDetailTiles({ getZoom: () => zoom, getSource: () => source } as unknown as MapLibreMap, "tiles");
    expect(source.tileSize).toBe(128);

    const tile = { tileSize: 128, tileID: { overscaleFactor: () => 1 } } as unknown as Tile;
    source.loadTile(tile);
    expect(tile.tileSize).toBe(512);
    expect(loadTile).toHaveBeenCalledWith(tile);

    zoom = 15;
    expect(source.tileSize).toBe(512);
  });
});
