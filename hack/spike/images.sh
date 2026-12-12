#!/usr/bin/env bash
# Builds the spike's Go workloads and gets them in front of the cluster:
# - relay is built into a container image (via ko) and loaded straight into
#   every kind node, since it has to run in-cluster.
# - jwtgen is a host-only CLI (check scripts and operators run it directly),
#   so it's just a regular `go build` into ./bin.
# Idempotent: safe to re-run after an edit to either program. Versions come
# from deploy/platform/versions.env.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
BIN_DIR="$REPO_ROOT/bin"

# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

detect_kind_provider

mkdir -p "$BIN_DIR"
export PATH="$BIN_DIR:$PATH"

install_ko() {
  if [[ -x "$BIN_DIR/ko" ]]; then
    local have
    have="$("$BIN_DIR/ko" version 2>/dev/null || true)"
    if [[ "$have" == "${KO_VERSION#v}" ]]; then
      echo "ko $KO_VERSION already installed in $BIN_DIR"
      return
    fi
  fi
  echo "Installing ko $KO_VERSION into $BIN_DIR..."
  GOBIN="$BIN_DIR" go install "github.com/google/ko@${KO_VERSION}"
}

go_arch() {
  case "$(uname -m)" in
    arm64|aarch64) echo "arm64" ;;
    x86_64|amd64) echo "amd64" ;;
    *) echo "unsupported arch for ko build: $(uname -m)" >&2; exit 1 ;;
  esac
}

build_relay_image() {
  echo "Building relay and loading it into kind cluster '$CLUSTER_NAME'..."
  # ko's "kind.local" repo loads the image straight into every node of
  # $KIND_CLUSTER_NAME. Build from a relative import path (not an absolute
  # one) and from $REPO_ROOT: ko's kind loader shells out per-node using the
  # provider it detects from KIND_EXPERIMENTAL_PROVIDER, and an absolute path
  # confused that detection in testing (it fell back to a bare "docker exec"
  # against a podman-backed node and failed to load the worker nodes).
  (
    cd "$REPO_ROOT"
    KO_DOCKER_REPO=kind.local \
      KIND_CLUSTER_NAME="$CLUSTER_NAME" \
      KIND_EXPERIMENTAL_PROVIDER="${KIND_EXPERIMENTAL_PROVIDER:-}" \
      "$BIN_DIR/ko" build --platform="linux/$(go_arch)" ./hack/spike/relay \
      > "$BIN_DIR/.relay-image"
  )
  echo "relay image: $(cat "$BIN_DIR/.relay-image")"
}

build_jwtgen_cli() {
  echo "Building jwtgen CLI into $BIN_DIR..."
  (cd "$REPO_ROOT" && go build -o "$BIN_DIR/jwtgen" ./hack/spike/jwtgen)
}

install_ko
build_relay_image
build_jwtgen_cli

echo "Spike images are built. relay image ref: $(cat "$BIN_DIR/.relay-image")"
