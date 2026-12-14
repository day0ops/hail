#!/usr/bin/env bash
# Installs the chart into the kind cluster (created if missing) using the
# images from `make images`, and waits for every workload to be ready.
# Idempotent: re-running upgrades the release in place.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck source=hack/platform.sh
source "$SCRIPT_DIR/platform.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

detect_kind_provider
ensure_cluster

# A cluster created before the Kiali/Jaeger port mappings existed is reused
# by ensure_cluster but cannot serve them.
published_ports="$("$CONTAINER_CLI" port "${CLUSTER_NAME}-control-plane" 2>/dev/null || true)"
for port in 8081 8082; do
  if [[ "$published_ports" != *":${port}"* ]]; then
    echo "ERROR: kind cluster '$CLUSTER_NAME' does not publish host port $port (it predates the Kiali/Jaeger mappings). Run 'make down && make up'." >&2
    exit 1
  fi
done

CONTEXT="kind-${CLUSTER_NAME}"
PROFILE="${PROFILE:-oss}"

# Fail fast instead of waiting out helm's timeout on ImagePullBackOff.
# Captured first: grep -q under pipefail can SIGPIPE the writer.
node_images="$("$CONTAINER_CLI" exec "${CLUSTER_NAME}-worker" crictl images 2>/dev/null || true)"
if [[ "$node_images" != *"kind.local/hail-trip-service"* ]]; then
  echo "ERROR: no kind.local images in cluster '$CLUSTER_NAME'. Run 'make images' first." >&2
  exit 1
fi

install_mesh
install_observability

IMAGE_TAG="$(cat "$REPO_ROOT/bin/.image-tag" 2>/dev/null || echo dev)"

# Simulators must run Recreate. Server-side apply cannot drop an existing
# rollingUpdate block, so a simulator Deployment still on RollingUpdate is
# deleted for helm to recreate.
for d in driver-simulator rider-simulator; do
  strategy="$(kubectl --context "$CONTEXT" -n rideshare get deployment "$d" \
    -o jsonpath='{.spec.strategy.type}' 2>/dev/null || true)"
  if [[ "$strategy" == "RollingUpdate" ]]; then
    kubectl --context "$CONTEXT" -n rideshare delete deployment "$d" \
      --cascade=foreground --ignore-not-found
  fi
done

# The chart owns the rideshare namespace, but helm needs it to exist to store
# the release. Create it and mark it as helm-owned so the chart adopts it.
kubectl --context "$CONTEXT" create namespace rideshare --dry-run=client -o yaml \
  | kubectl --context "$CONTEXT" apply -f - >/dev/null
kubectl --context "$CONTEXT" label namespace rideshare app.kubernetes.io/managed-by=Helm --overwrite
kubectl --context "$CONTEXT" annotate namespace rideshare \
  meta.helm.sh/release-name=hail meta.helm.sh/release-namespace=rideshare --overwrite

# --wait covers every Deployment and the NATS StatefulSet, in all namespaces
# the release owns.
helm upgrade --install hail "$REPO_ROOT/deploy/chart" \
  --kube-context "$CONTEXT" \
  --namespace rideshare \
  --set image.registry=kind.local \
  --set "image.tag=$IMAGE_TAG" \
  --set osrm.image.repository=kind.local/hail-osrm \
  --set "osrm.image.tag=$IMAGE_TAG" \
  --set "postgres.image=postgres:${POSTGRES_VERSION}" \
  --set "keycloak.image=$KEYCLOAK_IMAGE" \
  --set "keycloak.realmRenderImage=$YQ_IMAGE" \
  --wait --timeout 10m

# helm --wait does not cover the proxies kgateway and istiod create for the
# Gateways.
for gw in ingress waypoint; do
  kubectl --context "$CONTEXT" -n rideshare wait "gateway/$gw" --for=condition=Programmed --timeout=180s
  kubectl --context "$CONTEXT" -n rideshare wait "deploy/$gw" --for=condition=Available --timeout=180s
done

kubectl --context "$CONTEXT" get pods -A -l app.kubernetes.io/part-of=hail
echo "Hail is up in kind cluster '$CLUSTER_NAME'."
fixture_pw="$(helm get values hail --kube-context "$CONTEXT" --namespace rideshare --all --output json \
  | sed -n 's/.*"fixture":"\([^"]*\)".*/\1/p')"
echo "Kiali: http://localhost:8081/kiali"
echo "Jaeger: http://localhost:8082"
echo "Keycloak: http://localhost:8080/auth/realms/hail (admin console: http://localhost:8080/auth/admin, user: admin)"
echo "Demo logins (local-only fixtures): demo-rider-1, demo-rider-2, ops / ${fixture_pw:-<see keycloak.testPasswords.fixture>}"
echo "Admin password: kubectl --context $CONTEXT -n rideshare-infra get secret keycloak-credentials -o jsonpath='{.data.KEYCLOAK_ADMIN_PASSWORD}' | base64 -d"
