#!/usr/bin/env bash
# Usage: extract.sh <in.osm.pbf> <out.jsonl> [min entries]
# Turns addressed features and named POIs into one JSON object per line:
# {"label","kind","category","lat","lng"}, plus "notable":true on POIs tagged
# wikidata or wikipedia (the search ranks those first). Areas and lines are
# reduced to the mean of their first ring. Public transport is stations and
# stop areas (category "transit_stop"), not each platform and stop position.
# Near-duplicates are merged. The places service drops anything outside the
# service area polygon at load. Fails under the minimum, 10000 unless a test
# lowers it: the city has about 200000, so fewer means the extraction broke.
set -euo pipefail

in=$1
out=$2
min_entries=${3:-10000}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

osmium tags-filter "$in" \
  nwr/addr:housenumber \
  nwr/amenity nwr/shop nwr/tourism nwr/historic nwr/leisure \
  nwr/public_transport nwr/railway=station nwr/aeroway \
  -o "$tmp/filtered.osm.pbf" --overwrite
osmium export "$tmp/filtered.osm.pbf" -f geojsonseq --add-unique-id=type_id \
  -o "$tmp/features.geojsonseq" --overwrite
# Stop areas are plain relations, which osmium export leaves out.
osmium tags-filter "$tmp/filtered.osm.pbf" -R r/public_transport=stop_area \
  -o "$tmp/stop_areas.opl" --overwrite

# geojsonseq records are RS-prefixed (0x1e).
tr -d '\036' < "$tmp/features.geojsonseq" \
  | jq -nc --rawfile stop_areas "$tmp/stop_areas.opl" '
  def mean: add / length;
  def centroid:
    if .type == "Point" then .coordinates
    elif .type == "LineString" then .coordinates
    elif .type == "Polygon" then .coordinates[0]
    elif .type == "MultiPolygon" then .coordinates[0][0]
    else empty end
    | if (.[0] | type) == "number" then .
      else [(map(.[0]) | mean), (map(.[1]) | mean)] end;
  def r6: . * 1000000 | round / 1000000;
  def at($c): . + {lat: ($c[1] | r6), lng: ($c[0] | r6)};
  def notable($p):
    if ($p.wikidata // $p.wikipedia) != null then . + {notable: true} else . end;

  def addresses:
    .at as $c | .p as $p
    | if $p["addr:housenumber"] and $p["addr:street"] then
        # A shared entrance lists its numbers: "258;260".
        $p["addr:housenumber"] | split(";")[] | gsub("^\\s+|\\s+$"; "") | select(. != "")
        | {label: "\(.) \($p["addr:street"])", kind: "address", category: ""} | at($c)
      else empty end;

  def pois:
    .at as $c | .p as $p
    | ([$p.tourism, $p.historic, $p.amenity, $p.shop, $p.leisure,
        ($p.railway, $p.public_transport | select(. == "station")), $p.aeroway]
       | map(select(. != null)) | first) as $cat
    | if $cat then
        [$p.name, $p["addr:housename"]] | map(select(. != null)) | unique[]
        | {label: ., kind: "poi", category: $cat} | at($c) | notable($p)
      else empty end;

  # OPL escapes a character as %<hex code point>%.
  def unescape:
    [scan("%[0-9a-fA-F]+%|[^%]+")
     | if startswith("%") then
         [ascii_downcase | .[1:-1] | explode
          | reduce .[] as $d (0; . * 16 + $d - (if $d >= 97 then 87 else 48 end))] | implode
       else . end] | add // "";
  def field($prefix): map(select(startswith($prefix)) | .[1:]) | first // "" | split(",");

  # A stop area is placed at the mean of the stops and platforms it groups.
  def stops($at):
    split("\n")[] | select(. != "") | split(" ")
    | (field("T") | map(split("=") | {key: (.[0] | unescape), value: (.[1] | unescape)}) | from_entries) as $p
    | (field("M") | map(split("@")[0] | $at[.] // empty)) as $members
    | if $p.name and ($members | length) > 0 then
        {label: $p.name, kind: "poi", category: "transit_stop"}
        | at([($members | map(.[0]) | mean), ($members | map(.[1]) | mean)]) | notable($p)
      else empty end;

  def meters($a; $b):
    [($a.lat - $b.lat) * 111195, ($a.lng - $b.lng) * 111195 * ($a.lat * 3.141592653589793 / 180 | cos)]
    | map(. * .) | add | sqrt;

  # Same label nearby is one place: a building has many unit-level address
  # nodes. A notable entry wins, then anything more specific than a stop area.
  def merge_nearby:
    group_by([.label, .kind])[]
    | (if .[0].kind == "address" then 1000 else 100 end) as $radius
    | sort_by(.notable != true, .category == "transit_stop")
    | reduce .[] as $e ([]; if any(.[]; meters(.; $e) < $radius) then . else . + [$e] end)
    | .[];

  [inputs | {id, p: .properties, at: (.geometry | centroid)}] as $features
  # An area has twice the id of its way, or twice plus one that of its relation.
  | ([$features[] | select(.p.public_transport)
      | {key: (.id | if startswith("a") then (.[1:] | tonumber) as $n
                     | (if $n % 2 == 0 then "w" else "r" end) + ($n / 2 | floor | tostring)
                     else . end),
         value: .at}] | from_entries) as $at
  | [($features[] | addresses, pois), ($stop_areas | stops($at))]
  | merge_nearby' \
  > "$out"

entries=$(($(wc -l < "$out")))
echo "gazetteer: $entries entries, $(wc -c < "$out") bytes"
if ((entries < min_entries)); then
  echo "ERROR: the gazetteer has $entries entries, want at least $min_entries" >&2
  exit 1
fi
