#!/usr/bin/env bash
# Builds every service with ko straight into the kind cluster (created if
# missing) and loads the hail-osrm and hail-places-data images next to them.
# Images are tagged `dev` plus a per-run tag: ko's kind.local output is
# otherwise digest-only, and kind-loaded images have no repo digests to pin.
# Idempotent.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
BIN_DIR="$REPO_ROOT/bin"

# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

require_git_clone
detect_kind_provider
mkdir -p "$BIN_DIR"
export PATH="$BIN_DIR:$PATH"

install_ko
ensure_cluster

# A unique tag per run makes helm see a changed image and roll the pods;
# up.sh reads it from bin/.image-tag.
IMAGE_TAG="b$(date +%s)"

# up.sh compares this with the sources it finds. Taken before the build, so
# an edit made during it counts as newer.
IMAGE_SOURCES="$(image_sources_hash)"

# The web service embeds the Vite bundle, so it must exist before ko builds.
build_web() {
  echo "Building the rider web bundle..."
  make -C "$REPO_ROOT" web
}

build_services() {
  local svcs=() d svc
  for d in "$REPO_ROOT"/services/*/; do
    [[ -f "$d/main.go" ]] && svcs+=("$(basename "$d")")
  done
  echo "Building ${#svcs[@]} services into kind cluster '$CLUSTER_NAME'..."
  # Relative import paths from $REPO_ROOT: see hack/spike/images.sh for why
  # an absolute path breaks ko's kind loader under podman. One build per
  # service so --bare can name each image like the chart expects, e.g.
  # kind.local/hail-trip-service:dev.
  (
    cd "$REPO_ROOT"
    for svc in "${svcs[@]}"; do
      KO_DOCKER_REPO="kind.local/hail-$svc" \
        KIND_CLUSTER_NAME="$CLUSTER_NAME" \
        KIND_EXPERIMENTAL_PROVIDER="${KIND_EXPERIMENTAL_PROVIDER:-}" \
        "$BIN_DIR/ko" build --bare --tags "dev,$IMAGE_TAG" --platform="linux/$(go_arch)" "./services/$svc"
    done
  )
}

# Builds an image ($1) with make target $2 and loads it into kind as
# kind.local/hail-$3:$IMAGE_TAG. The build cache makes this quick when the
# image's sources have not changed.
load_data_image() {
  local local_ref=$1 target=$2 name=$3 kind_ref=kind.local/hail-$3:$IMAGE_TAG
  echo "Building $local_ref..."
  make -C "$REPO_ROOT" "$target" CONTAINER_CLI="$CONTAINER_CLI"
  # Retag so containerd sees the same name under docker and podman (podman
  # would otherwise store it as localhost/$local_ref).
  "$CONTAINER_CLI" tag "$local_ref" "$kind_ref"
  local tmp
  tmp="$(mktemp -d)"
  "$CONTAINER_CLI" save -o "$tmp/$name.tar" "$kind_ref"
  echo "Loading $kind_ref into kind cluster '$CLUSTER_NAME'..."
  kind load image-archive "$tmp/$name.tar" --name "$CLUSTER_NAME"
  rm -rf "$tmp"
}

build_web
build_services
load_data_image hail-osrm:dev image-osrm osrm
load_data_image hail-places-data:dev image-places-data places-data
echo "$IMAGE_TAG" > "$BIN_DIR/.image-tag"
echo "$IMAGE_SOURCES" > "$BIN_DIR/.image-sources"
echo "Images are loaded into kind cluster '$CLUSTER_NAME'."
