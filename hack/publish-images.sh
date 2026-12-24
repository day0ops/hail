#!/usr/bin/env bash
# Usage: IMAGE_PATH=<registry path> hack/publish-images.sh <tag>
# Builds every service for amd64 and arm64 and pushes it as
# $IMAGE_PATH/hail-<service>:<tag>. CI runs it, already logged in to the
# registry.
set -euo pipefail

TAG="${1:?usage: publish-images.sh <tag>}"
: "${IMAGE_PATH:?set IMAGE_PATH to the registry path}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN_DIR="$REPO_ROOT/bin"

# shellcheck source=hack/lib.sh
source "$REPO_ROOT/hack/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

cd "$REPO_ROOT"
mkdir -p "$BIN_DIR"
install_ko
# The web service embeds the Vite bundle, so it must exist before ko builds.
make web

for main in services/*/main.go; do
  svc="$(basename "$(dirname "$main")")"
  KO_DOCKER_REPO="$IMAGE_PATH/hail-$svc" "$BIN_DIR/ko" build --bare --tags "$TAG" \
    --platform=linux/amd64,linux/arm64 "./services/$svc"
done
