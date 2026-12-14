#!/usr/bin/env bash
# Usage: extract.sh <in.osm.pbf> <out.jsonl>
# Turns addressed features and named POIs into one JSON object per line:
# {"label","kind","category","lat","lng"}, plus "notable":true on POIs tagged
# wikidata or wikipedia (the search ranks those first). Areas and lines are
# reduced to the mean of their first ring. Near-duplicates are merged. The
# places service drops anything outside the service area polygon at load.
set -euo pipefail

in=$1
out=$2
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

osmium tags-filter "$in" \
  nwr/addr:housenumber \
  nwr/amenity nwr/shop nwr/tourism nwr/historic nwr/leisure \
  nwr/public_transport nwr/railway=station nwr/aeroway \
  -o "$tmp/filtered.osm.pbf" --overwrite
osmium export "$tmp/filtered.osm.pbf" -f geojsonseq --add-unique-id=type_id \
  -o "$tmp/features.geojsonseq" --overwrite

# geojsonseq records are RS-prefixed (0x1e): jq --seq reads them, and the
# tr strips the RS jq --seq echoes on output.
jq --seq -c '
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
  (.geometry | centroid) as $c
  | .properties as $p
  | (($p.wikidata // $p.wikipedia) != null) as $notable
  | (
      if ($p["addr:housenumber"] and $p["addr:street"]) then
        {label: "\($p["addr:housenumber"]) \($p["addr:street"])", kind: "address", category: ""}
      else empty end
    ),
    (
      ([$p.tourism, $p.historic, $p.amenity, $p.shop, $p.leisure, $p.railway, $p.public_transport, $p.aeroway] | map(select(. != null)) | first) as $cat
      | if $cat then
          ([$p.name, $p["addr:housename"]] | map(select(. != null)) | unique[])
          | {label: ., kind: "poi", category: $cat}
        else empty end
    )
  | . + {lat: ($c[1] | r6), lng: ($c[0] | r6)}
  | if $notable and .kind == "poi" then . + {notable: true} else . end
' "$tmp/features.geojsonseq" \
  | tr -d '\036' \
  | jq -s -c '
      # Same label nearby is one place: a building has many unit-level
      # address nodes. Addresses merge within about 1 km, POIs within 100 m.
      unique_by(
        (if .kind == "address" then 100 else 1000 end) as $grid
        | [.label, .kind, (.lat * $grid | round), (.lng * $grid | round)]
      ) | .[]' \
  > "$out"

echo "gazetteer: $(wc -l < "$out") entries, $(wc -c < "$out") bytes"
