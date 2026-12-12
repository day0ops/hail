#!/usr/bin/env bash
# Applies the spike's stand-in workloads (hack/spike/manifests/workloads.yaml,
# jwks.yaml) to the spike cluster. Builds/loads the relay image and the
# jwtgen CLI first (hack/spike/images.sh), substitutes relay's freshly-built
# image ref into workloads.yaml, and generates the jwks-content ConfigMap
# from `jwtgen -jwks` rather than hand-writing it. Idempotent: safe to re-run
# after editing a manifest or either Go program.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
BIN_DIR="$REPO_ROOT/bin"

# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

KCTX=(--context "$KUBECTL_CONTEXT")

"$SCRIPT_DIR/images.sh"

relay_image="$(cat "$BIN_DIR/.relay-image")"

# Substitutes every *_IMAGE_PLACEHOLDER in a manifest: the pinned images come
# from versions.env, relay's from the ko build this script just ran, so
# neither can drift from what versions.env/images.sh actually produced.
substitute_image_placeholders() {
  sed \
    -e "s#RELAY_IMAGE_PLACEHOLDER#${relay_image}#" \
    -e "s#ECHO_IMAGE_PLACEHOLDER#${ECHO_IMAGE}#" \
    -e "s#NGINX_IMAGE_PLACEHOLDER#${NGINX_IMAGE}#" \
    -e "s#CURL_IMAGE_PLACEHOLDER#${CURL_IMAGE}#" \
    "$1"
}

echo "Applying spike-app/spike-rogue workloads (relay image: $relay_image)..."
substitute_image_placeholders "$SCRIPT_DIR/manifests/workloads.yaml" \
  | kubectl "${KCTX[@]}" apply -f -

echo "Applying jwks Service..."
substitute_image_placeholders "$SCRIPT_DIR/manifests/jwks.yaml" \
  | kubectl "${KCTX[@]}" apply -f -

echo "Generating and applying the jwks-content ConfigMap from jwtgen -jwks..."
"$BIN_DIR/jwtgen" -jwks \
  | kubectl "${KCTX[@]}" create configmap jwks-content -n spike-app \
      --from-file=jwks.json=/dev/stdin --dry-run=client -o yaml \
  | kubectl "${KCTX[@]}" apply -f -

# Applied after the JWKS ConfigMap above, since its GatewayExtension's
# remote JWKS fetch needs the jwks Service already serving it. This is the
# sole owner of the spike-gw-routes HTTPRoute (see the comment in
# workloads.yaml) so a later re-run of this script can't drop its JWT
# TrafficPolicy filters.
echo "Applying the JWT ingress policy (spike-gw-routes, JWT auth, RBAC)..."
kubectl "${KCTX[@]}" apply -f "$SCRIPT_DIR/manifests/ingress-jwt.yaml"

# Force a fresh pull of relay's image: it's always tagged "latest" in kind's
# local image store, so an edit to relay's source needs its pod recreated
# even though the tag string in the Deployment spec never changes.
kubectl "${KCTX[@]}" -n spike-app delete pod -l app=relay --ignore-not-found >/dev/null
# jwks' pod needs to pick up a regenerated ConfigMap the same way.
kubectl "${KCTX[@]}" -n spike-app delete pod -l app=jwks --ignore-not-found >/dev/null

echo "Waiting for spike-app/spike-rogue workloads to roll out..."
kubectl "${KCTX[@]}" -n spike-app get deploy -o name \
  | xargs -I{} kubectl "${KCTX[@]}" -n spike-app rollout status {} --timeout=120s
kubectl "${KCTX[@]}" -n spike-app wait pod/curl --for=condition=Ready --timeout=120s
kubectl "${KCTX[@]}" -n spike-rogue wait pod/curl --for=condition=Ready --timeout=120s

echo "Spike workloads are up."
