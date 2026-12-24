# hail-osrm: a self-hosted OSRM routing service pre-baked with one
# pinned San Francisco OSM extract, so the demo never depends on a live
# OSRM data service.
#
# Base image: ghcr.io/project-osrm/osrm-backend, not Docker Hub's
# osrm/osrm-backend (that repo publishes amd64-only images for every tag).
# ghcr.io/project-osrm/osrm-backend publishes a proper multi-arch (amd64 +
# arm64) manifest for OSRM_IMAGE's pinned tag (verified with `podman manifest
# inspect`), so every stage below runs natively on this repo's arm64 podman
# host -- no --platform emulation needed.
ARG OSRM_IMAGE
ARG DEBIAN_IMAGE

# --- Stage 1: download the pinned San Francisco extract. --------------------
FROM ${DEBIAN_IMAGE} AS extract
ARG EXTRACT_URL
ARG EXTRACT_SHA256

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /data
RUN curl -fsSL -o sf.osm.pbf "$EXTRACT_URL" && \
    echo "$EXTRACT_SHA256  sf.osm.pbf" | sha256sum -c -

# --- Stage 2: preprocess the extract with OSRM's own toolchain. -------------
FROM ${OSRM_IMAGE} AS process
COPY --from=extract /data/sf.osm.pbf /data/sf.osm.pbf
WORKDIR /data
RUN osrm-extract -p /opt/car.lua sf.osm.pbf && \
    osrm-partition sf.osrm && \
    osrm-customize sf.osrm

# --- Stage 3: runtime image. -------------------------------------------------
FROM ${OSRM_IMAGE}
COPY --from=process /data /data
WORKDIR /data
EXPOSE 5000
ENTRYPOINT ["osrm-routed", "--algorithm", "mld", "/data/sf.osrm"]
