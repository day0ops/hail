import { describe, expect, it } from "vitest";
import { buildSoftStyle, ROUTE_BEFORE_LAYER } from "./style";

const ORIGIN = "http://localhost:8080";

function urls(style: ReturnType<typeof buildSoftStyle>): string[] {
  const out = [style.glyphs, typeof style.sprite === "string" ? style.sprite : undefined];
  for (const src of Object.values(style.sources)) {
    if ("url" in src) out.push(src.url);
    if ("tiles" in src) out.push(...(src.tiles ?? []));
  }
  return out.filter((u): u is string => typeof u === "string");
}

describe("buildSoftStyle", () => {
  const style = buildSoftStyle(ORIGIN);

  it("keeps every source, glyph and sprite URL on the given origin", () => {
    const all = urls(style);
    expect(all.length).toBeGreaterThanOrEqual(3);
    for (const u of all) expect(u.startsWith(`${ORIGIN}/`)).toBe(true);
  });

  it("follows the origin it is given and tolerates a trailing slash", () => {
    for (const u of urls(buildSoftStyle("https://hail.example.com/"))) {
      expect(u.startsWith("https://hail.example.com/tiles/")).toBe(true);
    }
  });

  it("uses no raster sources", () => {
    for (const src of Object.values(style.sources)) expect(src.type).toBe("vector");
  });

  it("only uses the warmed font stacks", () => {
    const allowed = new Set(["Noto Sans Regular", "Noto Sans Bold", "Noto Sans Italic"]);
    const used = style.layers.flatMap((l) => (l.type === "symbol" ? (l.layout?.["text-font"] ?? []) : []));
    expect(used.length).toBeGreaterThan(0);
    for (const f of used) expect(allowed.has(f as string)).toBe(true);
  });

  it("contains the layer routes are inserted before", () => {
    expect(style.layers.map((l) => l.id)).toContain(ROUTE_BEFORE_LAYER);
  });

  it("prefers English names and drops continent labels", () => {
    const labels = style.layers.filter((l) => l.type === "symbol");
    for (const l of labels) {
      expect(JSON.stringify(l.layout?.["text-field"])).toContain("name:en");
    }
    expect(style.layers.some((l) => l.id === "place-continent")).toBe(false);
  });

  it("has unique layer ids", () => {
    for (const { layers } of [style, buildSoftStyle(ORIGIN, { allDrivableRoads: true })]) {
      const ids = layers.map((l) => l.id);
      expect(new Set(ids).size).toBe(ids.length);
    }
  });
});

describe("buildSoftStyle allDrivableRoads", () => {
  const plain = buildSoftStyle(ORIGIN);
  const all = buildSoftStyle(ORIGIN, { allDrivableRoads: true });
  const layer = (style: typeof plain, id: string) => style.layers.find((l) => l.id === id);

  it("draws minor roads from city zoom", () => {
    expect(layer(all, "road-minor")?.minzoom).toBe(10);
    expect(layer(all, "road-minor-casing")?.minzoom).toBe(10);
  });

  it("draws drivable service roads from city zoom, without tracks and paths", () => {
    for (const id of ["road-drivable-service", "road-drivable-service-casing"]) {
      const l = layer(all, id);
      expect(l?.minzoom).toBe(10);
      expect(JSON.stringify(l && "filter" in l ? l.filter : null)).toContain('["literal",["service"]]');
    }
  });

  it("leaves the rider app's style alone", () => {
    expect(layer(plain, "road-minor")?.minzoom).toBe(12);
    expect(plain.layers.some((l) => l.id.includes("drivable"))).toBe(false);
    expect(buildSoftStyle(ORIGIN, { allDrivableRoads: false })).toEqual(plain);
    const ids = (s: typeof plain) => s.layers.map((l) => l.id).filter((id) => !id.includes("drivable"));
    expect(ids(all)).toEqual(ids(plain));
  });
});
