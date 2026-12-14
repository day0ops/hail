#!/usr/bin/env bash
# Mesh and gateway platform install: Gateway API CRDs, Istio ambient, and
# kgateway (OSS by default, Solo Enterprise for kgateway when
# PROFILE=enterprise and SOLO_LICENSE_KEY is set). Sourced by hack/up.sh,
# never executed directly. install_mesh needs CONTEXT (the kubectl context
# of the target cluster) and deploy/platform/versions.env's variables
# already in the caller's scope.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"

BIN_DIR="$REPO_ROOT/bin"
mkdir -p "$BIN_DIR"
export PATH="$BIN_DIR:$PATH"

# wait_for <timeout_s> <cmd...>
# Re-runs <cmd...> until it exits 0, or returns its last exit code once
# <timeout_s> seconds have elapsed.
wait_for() {
  local timeout_s="$1"; shift
  local deadline=$(( $(date +%s) + timeout_s ))
  local rc
  while true; do
    "$@" && return 0
    rc=$?
    if (( $(date +%s) >= deadline )); then
      return "$rc"
    fi
    sleep 2
  done
}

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

# apply_gateway_api_crds <file>
# Server-side apply (the CRDs are too large for client-side apply's
# last-applied-configuration annotation, which has a 262144-byte limit).
apply_gateway_api_crds() {
  kubectl --context "$CONTEXT" apply --server-side --force-conflicts -f "$1"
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
    kubectl --context "$CONTEXT" delete validatingadmissionpolicybinding safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    kubectl --context "$CONTEXT" delete validatingadmissionpolicy safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    wait_for 30 apply_gateway_api_crds "$tmp/experimental.yaml"
  fi

  rm -rf "$tmp"
}

install_istio_ambient() {
  echo "Installing Istio ${ISTIO_VERSION} (ambient profile)..."
  # The "otel-tracing" extensionProvider is only a name and an OTLP endpoint,
  # so it is safe before install_observability creates Jaeger: nothing uses
  # it until the Telemetry resource references it.
  istioctl install \
    --context "$CONTEXT" \
    --set profile=ambient \
    --set "meshConfig.extensionProviders[0].name=otel-tracing" \
    --set "meshConfig.extensionProviders[0].opentelemetry.port=4317" \
    --set "meshConfig.extensionProviders[0].opentelemetry.service=jaeger.observability.svc.cluster.local" \
    --skip-confirmation
}

gatewayclass_accepted() {
  local status
  status="$(kubectl --context "$CONTEXT" get gatewayclass kgateway -o jsonpath='{.status.conditions[?(@.type=="Accepted")].status}' 2>/dev/null)"
  [[ "$status" == "True" ]]
}

install_kgateway() {
  echo "Installing kgateway ${KGATEWAY_VERSION} CRDs..."
  helm upgrade --install kgateway-crds oci://cr.kgateway.dev/kgateway-dev/charts/kgateway-crds \
    --version "$KGATEWAY_VERSION" \
    --namespace kgateway-system --create-namespace \
    --kube-context "$CONTEXT"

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
    --kube-context "$CONTEXT" \
    --set controller.extraEnv.KGW_ENABLE_ISTIO_INTEGRATION=true \
    --set waypoint.enabled=true

  kubectl --context "$CONTEXT" -n kgateway-system wait deploy/kgateway --for=condition=Available --timeout=180s
  wait_for 60 gatewayclass_accepted
}

# install_kgateway_enterprise
# Same chart-install shape as install_kgateway, but targeting Solo
# Enterprise for kgateway's OCI charts instead of OSS kgateway's. Falls
# back to install_kgateway (logging why) whenever the gate in Global
# Constraints isn't met, since PROFILE=enterprise alone never installs
# anything that needs a license to run.
install_kgateway_enterprise() {
  if [[ "$PROFILE" != "enterprise" || -z "${SOLO_LICENSE_KEY:-}" ]]; then
    echo "PROFILE=enterprise but SOLO_LICENSE_KEY is not set; skipping Solo Enterprise for kgateway and installing OSS kgateway instead."
    install_kgateway
    return
  fi

  echo "Installing Solo Enterprise for kgateway ${ENTERPRISE_KGATEWAY_VERSION} CRDs..."
  helm upgrade --install kgateway-crds oci://us-docker.pkg.dev/solo-public/enterprise-kgateway/charts/enterprise-kgateway-crds \
    --version "$ENTERPRISE_KGATEWAY_VERSION" \
    --namespace kgateway-system --create-namespace \
    --kube-context "$CONTEXT"

  # The license is passed as a Secret built from a short-lived temp file,
  # never as a --set/--set-string value, so SOLO_LICENSE_KEY never appears
  # in this script's own output or in `ps` argv for the helm/kubectl
  # processes it starts.
  local tmp license_file
  tmp="$(mktemp -d)"
  license_file="$tmp/license.key"
  (umask 077 && printf '%s' "$SOLO_LICENSE_KEY" > "$license_file")
  kubectl --context "$CONTEXT" create secret generic enterprise-kgateway-license \
    -n kgateway-system \
    --from-file=enterprise-kgateway-license-key="$license_file" \
    --dry-run=client -o yaml | kubectl --context "$CONTEXT" apply -f - >/dev/null
  rm -rf "$tmp"

  echo "Installing Solo Enterprise for kgateway ${ENTERPRISE_KGATEWAY_VERSION} with Istio ambient integration enabled..."
  helm upgrade --install kgateway oci://us-docker.pkg.dev/solo-public/enterprise-kgateway/charts/enterprise-kgateway \
    --version "$ENTERPRISE_KGATEWAY_VERSION" \
    --namespace kgateway-system \
    --kube-context "$CONTEXT" \
    --set licensing.secretName=enterprise-kgateway-license \
    --set licensing.createSecret=false \
    --set controller.extraEnv.KGW_ENABLE_ISTIO_INTEGRATION=true \
    --set waypoint.enabled=true

  kubectl --context "$CONTEXT" -n kgateway-system wait deploy/kgateway --for=condition=Available --timeout=180s
  wait_for 60 gatewayclass_accepted
}

install_mesh() {
  install_istioctl
  install_gateway_api_crds
  install_istio_ambient
  if [[ "$PROFILE" == "enterprise" ]]; then
    install_kgateway_enterprise
  else
    install_kgateway
  fi
  # Put the kgateway control plane in the ambient mesh.
  kubectl --context "$CONTEXT" label namespace kgateway-system istio.io/dataplane-mode=ambient --overwrite
}
