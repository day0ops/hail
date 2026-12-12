#!/usr/bin/env bash
# Brings up the spike cluster: kind cluster, Gateway API CRDs (both the
# standard and experimental channels), Istio ambient profile, and kgateway
# with its Istio ambient integration enabled. Idempotent: safe to re-run
# against an already-up cluster. Versions come from
# deploy/platform/versions.env.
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

KCTX=(--context "$KUBECTL_CONTEXT")

install_istioctl() {
  if [[ -x "$BIN_DIR/istioctl" ]]; then
    local have
    have="$("$BIN_DIR/istioctl" version --remote=false --short 2>/dev/null || true)"
    if [[ "$have" == *"$ISTIO_VERSION"* ]]; then
      echo "istioctl $ISTIO_VERSION already installed in $BIN_DIR"
      return
    fi
  fi

  local os arch asset tmp
  case "$(uname -s)" in
    Darwin) os="osx" ;;
    Linux) os="linux" ;;
    *) echo "unsupported OS for istioctl download: $(uname -s)" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    arm64|aarch64) arch="arm64" ;;
    x86_64|amd64) arch="amd64" ;;
    *) echo "unsupported arch for istioctl download: $(uname -m)" >&2; exit 1 ;;
  esac
  asset="istio-${ISTIO_VERSION}-${os}-${arch}.tar.gz"
  tmp="$(mktemp -d)"
  echo "Downloading istioctl ${ISTIO_VERSION} (${asset})..."
  curl -sSL "https://github.com/istio/istio/releases/download/${ISTIO_VERSION}/${asset}" -o "$tmp/istio.tar.gz"
  tar -xzf "$tmp/istio.tar.gz" -C "$tmp"
  install -m 0755 "$tmp"/istio-*/bin/istioctl "$BIN_DIR/istioctl"
  rm -rf "$tmp"
}

create_or_check_cluster() {
  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
    # kind names the (single) control-plane node "<cluster>-control-plane"
    # regardless of provider; inspect it with whichever CLI that provider
    # actually drives ($CONTAINER_CLI, set by detect_kind_provider).
    local node="${CLUSTER_NAME}-control-plane"
    local current_image
    current_image="$("$CONTAINER_CLI" inspect --format '{{.Config.Image}}' "$node" 2>/dev/null || true)"
    if [[ -z "$current_image" ]]; then
      echo "ERROR: kind cluster '$CLUSTER_NAME' exists but no control-plane node container '$node' was found via '$CONTAINER_CLI'." >&2
      exit 1
    fi
    # The runtime normalizes the image reference (adds a docker.io/ prefix,
    # drops the tag when a digest is present), so compare by digest only.
    if [[ "${current_image##*@}" != "${KIND_NODE_IMAGE##*@}" ]]; then
      echo "ERROR: kind cluster '$CLUSTER_NAME' already exists with node image '$current_image', expected '$KIND_NODE_IMAGE'." >&2
      echo "Run 'make spike-down' first, or delete it manually, to recreate with the pinned image." >&2
      exit 1
    fi
    echo "kind cluster '$CLUSTER_NAME' already exists with the expected node image."
    return
  fi

  echo "Creating kind cluster '$CLUSTER_NAME' (node image: $KIND_NODE_IMAGE)..."
  kind create cluster \
    --name "$CLUSTER_NAME" \
    --image "$KIND_NODE_IMAGE" \
    --config "$SCRIPT_DIR/../kind.yaml"
}

# apply_gateway_api_crds <file>
# Server-side apply (the CRDs are too large for client-side apply's
# last-applied-configuration annotation, which has a 262144-byte limit).
apply_gateway_api_crds() {
  kubectl "${KCTX[@]}" apply --server-side --force-conflicts -f "$1"
}

install_gateway_api_crds() {
  local tmp url
  # The experimental channel is a strict superset of the standard channel:
  # every standard CRD (HTTPRoute, Gateway, GatewayClass, ...) plus
  # experimental-only ones (TCPRoute, ...). Applying it installs both
  # channels' CRDs in one manifest.
  url="https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/experimental-install.yaml"
  tmp="$(mktemp -d)"
  curl -sSL "$url" -o "$tmp/experimental.yaml"

  echo "Installing Gateway API ${GATEWAY_API_VERSION} CRDs (experimental channel, a superset of standard)..."
  # The manifest ships a safe-upgrades ValidatingAdmissionPolicy that denies
  # converting an existing standard-channel CRD straight to experimental. On
  # a clean cluster there is nothing to convert yet, so this succeeds as-is.
  # If a prior standard-only install left CRDs on the standard channel, drop
  # the guard and retry (wait_for, not a fixed sleep) until the apiserver's
  # admission cache notices the deletion; the retried apply's own manifest
  # recreates the guard policy once every CRD is already experimental.
  if ! apply_gateway_api_crds "$tmp/experimental.yaml"; then
    echo "Guarded by safe-upgrades ValidatingAdmissionPolicy; dropping it and retrying..."
    kubectl "${KCTX[@]}" delete validatingadmissionpolicybinding safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    kubectl "${KCTX[@]}" delete validatingadmissionpolicy safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    wait_for 30 apply_gateway_api_crds "$tmp/experimental.yaml"
  fi

  rm -rf "$tmp"
}

install_istio_ambient() {
  echo "Installing Istio ${ISTIO_VERSION} (ambient profile)..."
  # The OpenTelemetry extensionProvider ("otel-tracing") is just a name and
  # an OTLP endpoint in meshConfig; it's harmless to configure before Jaeger
  # itself exists (hack/spike/manifests/tracing.yaml, applied by
  # check-09-tracing.sh) -- nothing uses it until a Telemetry resource
  # references the provider by name.
  istioctl install \
    --context "$KUBECTL_CONTEXT" \
    --set profile=ambient \
    --set "meshConfig.extensionProviders[0].name=otel-tracing" \
    --set "meshConfig.extensionProviders[0].opentelemetry.port=4317" \
    --set "meshConfig.extensionProviders[0].opentelemetry.service=jaeger.spike-observability.svc.cluster.local" \
    --skip-confirmation
}

install_kgateway() {
  echo "Installing kgateway ${KGATEWAY_VERSION} CRDs..."
  helm upgrade --install kgateway-crds oci://cr.kgateway.dev/kgateway-dev/charts/kgateway-crds \
    --version "$KGATEWAY_VERSION" \
    --namespace kgateway-system --create-namespace \
    --kube-context "$KUBECTL_CONTEXT"

  # waypoint.enabled sets KGW_INGRESS_USE_WAYPOINTS: ingress traffic to a
  # Service labeled istio.io/ingress-use-waypoint=true is sent to its
  # ClusterIP instead of pod IPs, so ztunnel can route it through the
  # Service's Istio waypoint. Without this, kgateway's Envoy only ever
  # addresses pod IPs (EDS), which ztunnel never sends through a waypoint
  # scoped to Service traffic (ambient's waypoint default).
  echo "Installing kgateway ${KGATEWAY_VERSION} with Istio ambient integration enabled..."
  helm upgrade --install kgateway oci://cr.kgateway.dev/kgateway-dev/charts/kgateway \
    --version "$KGATEWAY_VERSION" \
    --namespace kgateway-system \
    --kube-context "$KUBECTL_CONTEXT" \
    --set controller.extraEnv.KGW_ENABLE_ISTIO_INTEGRATION=true \
    --set waypoint.enabled=true

  kubectl "${KCTX[@]}" -n kgateway-system wait deploy/kgateway --for=condition=Available --timeout=180s
  wait_for 60 gatewayclass_accepted
}

gatewayclass_accepted() {
  local status
  status="$(kubectl "${KCTX[@]}" get gatewayclass kgateway -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}' 2>/dev/null)"
  [[ "$status" == "True" ]]
}

install_istioctl
create_or_check_cluster
install_gateway_api_crds
install_istio_ambient
install_kgateway

echo "Spike cluster '$CLUSTER_NAME' is up."
