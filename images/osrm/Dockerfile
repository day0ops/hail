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

# --- Stage 1: cut the pinned extract down to San Francisco. -----------------
# Runs on the build host's native architecture: osmium-tool doesn't need
# OSRM's binaries and Debian ships it for arm64, so this stage avoids
# emulation entirely.
FROM ${DEBIAN_IMAGE} AS extract
ARG EXTRACT_URL
ARG EXTRACT_SHA256
ARG SF_BBOX

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates curl osmium-tool && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /data
RUN curl -fsSL -o norcal.osm.pbf "$EXTRACT_URL" && \
    echo "$EXTRACT_SHA256  norcal.osm.pbf" | sha256sum -c - && \
    osmium extract --bbox="$SF_BBOX" --overwrite -o sf.osm.pbf norcal.osm.pbf && \
    rm norcal.osm.pbf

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
