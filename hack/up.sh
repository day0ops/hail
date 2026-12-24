#!/usr/bin/env bash
# Installs the chart into the kind cluster (created if missing) using the
# images from `make images`, and waits for every workload to be ready.
# HAIL_VERSION=v0.1.0 installs that published chart and its images instead.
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

HAIL_VERSION="${HAIL_VERSION:-}"
HAIL_CHART=oci://australia-southeast1-docker.pkg.dev/field-engineering-apac/kasunt/charts/hail
if [[ "$HAIL_VERSION" == [0-9]*.*.* ]]; then
  HAIL_VERSION="v$HAIL_VERSION"
fi
if [[ -n "$HAIL_VERSION" ]]; then
  HAIL_CHART_VERSION="$(chart_version "$HAIL_VERSION")"
else
  require_git_clone
fi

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
RELEASE=hail
APP_NS=rideshare
PROFILE="${PROFILE:-oss}"

if [[ -z "$HAIL_VERSION" ]]; then
  require_local_images
fi

install_mesh
install_observability

if [[ -n "$HAIL_VERSION" ]]; then
  CHART="$(cached_chart "$HAIL_CHART" "$HAIL_CHART_VERSION")"
  chart_args=()
else
  CHART="$REPO_ROOT/deploy/chart"
  IMAGE_TAG="$(cat "$REPO_ROOT/bin/.image-tag" 2>/dev/null || echo dev)"
  chart_args=(
    --set image.registry=kind.local
    --set "image.tag=$IMAGE_TAG"
    --set osrm.image.repository=kind.local/hail-osrm
    --set "osrm.image.tag=$IMAGE_TAG"
    --set placesData.image.repository=kind.local/hail-places-data
    --set "placesData.image.tag=$IMAGE_TAG"
    --set "nats.container.image.fullImageName=$NATS_IMAGE"
    --set "postgres.image=$POSTGRES_IMAGE"
    --set "keycloak.image=$KEYCLOAK_IMAGE"
    --set "keycloak.realmRenderImage=$YQ_IMAGE"
  )
fi

# Simulators must run Recreate. Server-side apply cannot drop an existing
# rollingUpdate block, so a simulator Deployment still on RollingUpdate is
# deleted for helm to recreate.
for d in driver-simulator rider-simulator; do
  strategy="$(kubectl --context "$CONTEXT" -n "$APP_NS" get deployment "$d" \
    -o jsonpath='{.spec.strategy.type}' 2>/dev/null || true)"
  if [[ "$strategy" == "RollingUpdate" ]]; then
    kubectl --context "$CONTEXT" -n "$APP_NS" delete deployment "$d" \
      --cascade=foreground --ignore-not-found
  fi
done

# The chart owns the app namespace, but helm needs it to exist to store
# the release. Create it and mark it as helm-owned so the chart adopts it.
kubectl --context "$CONTEXT" create namespace "$APP_NS" --dry-run=client -o yaml \
  | kubectl --context "$CONTEXT" apply -f - >/dev/null
kubectl --context "$CONTEXT" label namespace "$APP_NS" app.kubernetes.io/managed-by=Helm --overwrite
kubectl --context "$CONTEXT" annotate namespace "$APP_NS" \
  meta.helm.sh/release-name="$RELEASE" meta.helm.sh/release-namespace="$APP_NS" --overwrite

# IANA zone for the seeded ride history; override with SEED_TIME_ZONE.
host_time_zone() {
  local tz=""
  if [ -L /etc/localtime ]; then
    tz="$(readlink /etc/localtime | sed 's#.*/zoneinfo/##')"
  fi
  if [ -z "$tz" ] && [ -r /etc/timezone ]; then
    tz="$(cat /etc/timezone)"
  fi
  if [ -z "$tz" ] && command -v timedatectl >/dev/null 2>&1; then
    tz="$(timedatectl show --property=Timezone --value 2>/dev/null || true)"
  fi
  echo "${tz:-UTC}"
}
SEED_TIME_ZONE="${SEED_TIME_ZONE:-$(host_time_zone)}"

# --wait covers every Deployment and the NATS StatefulSet, in all namespaces
# the release owns.
helm upgrade --install "$RELEASE" "$CHART" \
  --kube-context "$CONTEXT" \
  --namespace "$APP_NS" \
  --values "$REPO_ROOT/deploy/platform/local-values.yaml" \
  ${chart_args[@]+"${chart_args[@]}"} \
  --set "history.seedTimeZone=$SEED_TIME_ZONE" \
  --wait --timeout 10m

# helm --wait does not cover the proxies kgateway and istiod create for the
# Gateways.
for gw in ingress waypoint; do
  kubectl --context "$CONTEXT" -n "$APP_NS" wait "gateway/$gw" --for=condition=Programmed --timeout=180s
  kubectl --context "$CONTEXT" -n "$APP_NS" wait "deploy/$gw" --for=condition=Available --timeout=180s
done

fixture_pw="$(kubectl --context "$CONTEXT" -n rideshare-infra get secret keycloak-credentials \
  -o jsonpath='{.data.FIXTURE_PASSWORD}' | base64 -d)"
if [[ -z "$fixture_pw" ]]; then
  echo "ERROR: Secret rideshare-infra/keycloak-credentials has no FIXTURE_PASSWORD." >&2
  exit 1
fi
check_realm_claim http://localhost:8080/auth demo-rider-1 "$fixture_pw" guest

if [[ -z "$HAIL_VERSION" ]]; then
  prune_node_images "$IMAGE_TAG"
fi

kubectl --context "$CONTEXT" get pods -A -l app.kubernetes.io/part-of=hail
echo "Hail is up in kind cluster '$CLUSTER_NAME'."
echo "Kiali: http://localhost:8081/kiali"
echo "Jaeger: http://localhost:8082"
echo "Keycloak: http://localhost:8080/auth/realms/hail (admin console: http://localhost:8080/auth/admin, user: admin)"
echo "Demo logins (local-only fixtures): demo-rider-1, demo-rider-2, ops / ${fixture_pw}"
echo "Admin password: kubectl --context $CONTEXT -n rideshare-infra get secret keycloak-credentials -o jsonpath='{.data.KEYCLOAK_ADMIN_PASSWORD}' | base64 -d"
