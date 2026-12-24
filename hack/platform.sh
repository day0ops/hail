#!/usr/bin/env bash
# Mesh, gateway and observability platform install: Gateway API CRDs, Istio
# ambient, kgateway (OSS by default, Solo Enterprise for kgateway when
# PROFILE=enterprise and SOLO_LICENSE_KEY is set), and Prometheus/Jaeger/Kiali.
# Sourced by hack/up.sh, never executed directly. install_mesh and
# install_observability need CONTEXT (the kubectl context of the target
# cluster) and deploy/platform/versions.env's variables already in the
# caller's scope.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"

BIN_DIR="$REPO_ROOT/bin"
# Downloads kept so that a second `make up` needs no internet.
CACHE_DIR="$BIN_DIR/cache"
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

# sha256_of <file>
sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1"
  else
    shasum -a 256 "$1"
  fi | cut -d ' ' -f 1
}

# expected_sha256 <file>
# Prints the checksum pinned for the file's name in
# deploy/platform/checksums.txt, or else the one recorded when it was
# downloaded.
expected_sha256() {
  local pinned
  pinned="$(awk -v name="${1##*/}" '$2 == name { print $1 }' "$REPO_ROOT/deploy/platform/checksums.txt")"
  if [[ -n "$pinned" ]]; then
    echo "$pinned"
  else
    cat "$1.sha256" 2>/dev/null || true
  fi
}

# cached_file <name> <cmd...>
# Prints the path of <name> in bin/cache. When it is missing or damaged,
# <cmd...> downloads it first, by creating <name> in its working directory.
# Only a complete download that matches a pinned checksum is kept.
cached_file() {
  local name="$1" file="$CACHE_DIR/$1" tmp; shift
  if [[ -f "$file" && "$(sha256_of "$file")" == "$(expected_sha256 "$file")" ]]; then
    echo "$file"
    return
  fi
  echo "Downloading $name..." >&2
  rm -f "$file" "$file.sha256"
  mkdir -p "$CACHE_DIR"
  tmp="$(mktemp -d "$CACHE_DIR/.download.XXXXXX")" || return 1
  if ! (cd "$tmp" && "$@" >&2 && [[ -f "$name" ]]); then
    rm -rf "$tmp"
    echo "ERROR: could not download $name." >&2
    return 1
  fi
  sha256_of "$tmp/$name" > "$file.sha256"
  if [[ "$(cat "$file.sha256")" != "$(expected_sha256 "$file")" ]]; then
    rm -rf "$tmp" "$file.sha256"
    echo "ERROR: $name does not match its checksum in deploy/platform/checksums.txt." >&2
    return 1
  fi
  mv "$tmp/$name" "$file" || return 1
  rm -rf "$tmp"
  echo "$file"
}

# cached_chart <chart ref> <version> [helm pull flags...]
# Prints the path of the packaged chart in bin/cache.
cached_chart() {
  local ref="$1" version="$2"; shift 2
  cached_file "${ref##*/}-$version.tgz" helm pull "$ref" --version "$version" "$@"
}

# apply_gateway_api_crds <file>
# Server-side apply (the CRDs are too large for client-side apply's
# last-applied-configuration annotation, which has a 262144-byte limit).
apply_gateway_api_crds() {
  kubectl --context "$CONTEXT" apply --server-side --force-conflicts -f "$1"
}

install_gateway_api_crds() {
  local asset=experimental-install.yaml crds
  # The experimental channel is a strict superset of the standard channel:
  # every standard CRD (HTTPRoute, Gateway, GatewayClass, ...) plus
  # experimental-only ones (TCPRoute, ...). Applying it installs both
  # channels' CRDs in one manifest.
  crds="gateway-api-${GATEWAY_API_VERSION}-${asset}"
  crds="$(cached_file "$crds" curl -fsSL -o "$crds" \
    "https://github.com/kubernetes-sigs/gateway-api/releases/download/${GATEWAY_API_VERSION}/${asset}")"

  echo "Installing Gateway API ${GATEWAY_API_VERSION} CRDs (experimental channel, a superset of standard)..."
  # The manifest ships a safe-upgrades ValidatingAdmissionPolicy that denies
  # converting an existing standard-channel CRD straight to experimental. On
  # a clean cluster there is nothing to convert yet, so this succeeds as-is.
  # If a prior standard-only install left CRDs on the standard channel, drop
  # the guard and retry (wait_for, not a fixed sleep) until the apiserver's
  # admission cache notices the deletion; the retried apply's own manifest
  # recreates the guard policy once every CRD is already experimental.
  if ! apply_gateway_api_crds "$crds"; then
    echo "Guarded by safe-upgrades ValidatingAdmissionPolicy; dropping it and retrying..."
    kubectl --context "$CONTEXT" delete validatingadmissionpolicybinding safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    kubectl --context "$CONTEXT" delete validatingadmissionpolicy safe-upgrades.gateway.networking.k8s.io --ignore-not-found
    wait_for 30 apply_gateway_api_crds "$crds"
  fi
}

install_istio_ambient() {
  echo "Installing Istio ${ISTIO_VERSION} (ambient profile)..."
  # The "otel-tracing" extensionProvider is only a name and an OTLP endpoint,
  # so it is safe before install_observability creates Jaeger: nothing uses
  # it until the Telemetry resource references it. MERGE_SLASHES makes
  # waypoint path policies match "//ops" as "/ops". Re-running this on an
  # existing cluster applies changed settings in place. The default hub,
  # registry.istio.io, refuses anonymous pulls; Docker Hub has the same images.
  istioctl install \
    --context "$CONTEXT" \
    --set profile=ambient \
    --set hub=docker.io/istio \
    --set meshConfig.pathNormalization.normalization=MERGE_SLASHES \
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
  local repo=oci://cr.kgateway.dev/kgateway-dev/charts chart
  echo "Installing kgateway ${KGATEWAY_VERSION} CRDs..."
  chart="$(cached_chart "$repo/kgateway-crds" "$KGATEWAY_VERSION")"
  helm upgrade --install kgateway-crds "$chart" \
    --namespace kgateway-system --create-namespace \
    --kube-context "$CONTEXT"

  # waypoint.enabled sets KGW_INGRESS_USE_WAYPOINTS: ingress traffic to a
  # Service labeled istio.io/ingress-use-waypoint=true is sent to its
  # ClusterIP instead of pod IPs, so ztunnel can route it through the
  # Service's Istio waypoint. Without this, kgateway's Envoy only ever
  # addresses pod IPs (EDS), which ztunnel never sends through a waypoint
  # scoped to Service traffic (ambient's waypoint default).
  echo "Installing kgateway ${KGATEWAY_VERSION} with Istio ambient integration enabled..."
  chart="$(cached_chart "$repo/kgateway" "$KGATEWAY_VERSION")"
  helm upgrade --install kgateway "$chart" \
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

  local repo=oci://us-docker.pkg.dev/solo-public/enterprise-kgateway/charts chart
  echo "Installing Solo Enterprise for kgateway ${ENTERPRISE_KGATEWAY_VERSION} CRDs..."
  chart="$(cached_chart "$repo/enterprise-kgateway-crds" "$ENTERPRISE_KGATEWAY_VERSION")"
  helm upgrade --install kgateway-crds "$chart" \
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
  chart="$(cached_chart "$repo/enterprise-kgateway" "$ENTERPRISE_KGATEWAY_VERSION")"
  helm upgrade --install kgateway "$chart" \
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

# install_observability
# Deploys Jaeger (OTLP ingest for the mesh-wide Telemetry resource installed
# here too), Prometheus and Kiali into the "observability" namespace. Makes
# real the jaeger.observability.svc.cluster.local:4317 address install_mesh's
# otel-tracing extensionProvider already points at.
install_observability() {
  local chart
  echo "Deploying the observability namespace (ambient, no waypoint) and Jaeger ${JAEGER_VERSION}..."
  # Jaeger's all-in-one bundles collector, query and in-memory storage in one
  # process; JAEGER_LISTEN_HOST moves its bind address from localhost to
  # 0.0.0.0 so the container's ports are reachable from other pods. Only
  # query-http gets a pinned nodePort (the kind host-port mapping target);
  # otlp-grpc/otlp-http get auto-assigned node ports since nothing outside
  # the cluster calls them directly.
  kubectl --context "$CONTEXT" apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: observability
  labels:
    istio.io/dataplane-mode: ambient
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: jaeger
  namespace: observability
  labels:
    app: jaeger
spec:
  replicas: 1
  selector:
    matchLabels:
      app: jaeger
  template:
    metadata:
      labels:
        app: jaeger
    spec:
      containers:
        - name: jaeger
          image: ${JAEGER_IMAGE}
          env:
            - name: JAEGER_LISTEN_HOST
              value: "0.0.0.0"
          ports:
            - name: otlp-grpc
              containerPort: 4317
            - name: otlp-http
              containerPort: 4318
            - name: query-http
              containerPort: 16686
          readinessProbe:
            httpGet:
              path: /
              port: query-http
            initialDelaySeconds: 2
            periodSeconds: 2
---
apiVersion: v1
kind: Service
metadata:
  name: jaeger
  namespace: observability
spec:
  type: NodePort
  selector:
    app: jaeger
  ports:
    - name: otlp-grpc
      port: 4317
      targetPort: otlp-grpc
      # The chart's kgateway ListenerPolicy sends traces here over gRPC;
      # without appProtocol: grpc, its Envoy cluster defaults to
      # HTTP/1.1 and every span export fails.
      appProtocol: grpc
    - name: otlp-http
      port: 4318
      targetPort: otlp-http
    - name: query-http
      port: 16686
      targetPort: query-http
      nodePort: 30082
---
# Mesh-wide: every waypoint picks this up via the otel-tracing
# extensionProvider install_istio_ambient already configured, so east-west
# and ingress-through-waypoint hops both get a span.
apiVersion: telemetry.istio.io/v1
kind: Telemetry
metadata:
  name: mesh-default
  namespace: istio-system
spec:
  tracing:
    - providers:
        - name: otel-tracing
      randomSamplingPercentage: 100
EOF
  kubectl --context "$CONTEXT" -n observability wait deploy/jaeger --for=condition=Available --timeout=120s

  echo "Installing Prometheus ${PROMETHEUS_CHART_VERSION}..."
  chart="$(cached_chart prometheus "$PROMETHEUS_CHART_VERSION" \
    --repo https://prometheus-community.github.io/helm-charts)"
  # Only the Prometheus server itself is needed (Kiali's service graph and
  # the 5s scrape interval); the chart's alertmanager/kube-state-metrics/
  # node-exporter/pushgateway extras are disabled to stay within the laptop
  # resource guideline.
  helm upgrade --install prometheus "$chart" \
    --namespace observability \
    --kube-context "$CONTEXT" \
    --set alertmanager.enabled=false \
    --set kube-state-metrics.enabled=false \
    --set prometheus-node-exporter.enabled=false \
    --set prometheus-pushgateway.enabled=false \
    --set server.global.scrape_interval=5s \
    --set server.global.scrape_timeout=5s
  kubectl --context "$CONTEXT" -n observability wait deploy/prometheus-server --for=condition=Available --timeout=180s

  echo "Installing Kiali ${KIALI_CHART_VERSION}..."
  chart="$(cached_chart kiali-server "$KIALI_CHART_VERSION" --repo https://kiali.org/helm-charts)"
  # anonymous auth: no login flow exists yet (a later phase), and this is a
  # disposable local kind cluster, not anything public. Kiali's own default
  # for external_services.prometheus.url assumes Prometheus lives in the
  # Istio control plane namespace (istio-system); it doesn't here, so it's
  # pointed explicitly at this Prometheus's in-cluster Service. Istio's
  # control plane needs no override: Kiali's own default already assumes
  # istio-system, which is where it actually is.
  helm upgrade --install kiali "$chart" \
    --namespace observability \
    --kube-context "$CONTEXT" \
    --set auth.strategy=anonymous \
    --set deployment.image_pull_policy=IfNotPresent \
    --set external_services.prometheus.url=http://prometheus-server.observability.svc.cluster.local:80
  kubectl --context "$CONTEXT" -n observability wait deploy/kiali --for=condition=Available --timeout=180s

  # The kiali-server chart only creates a ClusterIP Service for its web UI;
  # this separate NodePort Service exposes it on the kind host-port mapping
  # (8081 -> 30081) instead of fighting the chart's values schema for one.
  kubectl --context "$CONTEXT" apply -f - <<EOF
apiVersion: v1
kind: Service
metadata:
  name: kiali-nodeport
  namespace: observability
spec:
  type: NodePort
  selector:
    app.kubernetes.io/name: kiali
    app.kubernetes.io/instance: kiali
  ports:
    - name: http
      port: 20001
      targetPort: 20001
      nodePort: 30081
EOF
}
