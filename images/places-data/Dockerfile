# hail-places-data: the San Francisco gazetteer (addresses and POIs) for the
# places service, cut from the same pinned OSM extract as hail-osrm
# (images/osrm/extract.env). The image only carries /data/gazetteer.jsonl;
# the places pod copies it into an emptyDir with an initContainer.
ARG DEBIAN_IMAGE
ARG BUSYBOX_IMAGE

FROM ${DEBIAN_IMAGE} AS gazetteer
ARG EXTRACT_URL
ARG EXTRACT_SHA256
ARG SF_BBOX

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl osmium-tool jq && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /data
COPY extract.sh /usr/local/bin/extract.sh
RUN curl -fsSL -o norcal.osm.pbf "$EXTRACT_URL" && \
    echo "$EXTRACT_SHA256  norcal.osm.pbf" | sha256sum -c - && \
    osmium extract --bbox="$SF_BBOX" --overwrite -o sf.osm.pbf norcal.osm.pbf && \
    rm norcal.osm.pbf && \
    extract.sh sf.osm.pbf gazetteer.jsonl

FROM ${BUSYBOX_IMAGE}
COPY --from=gazetteer /data/gazetteer.jsonl /data/gazetteer.jsonl
