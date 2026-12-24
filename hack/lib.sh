#!/usr/bin/env bash
# Shared helpers for hack scripts (the app install, the demo controls and
# the spike): kind provider detection, Go tool installs, cluster creation,
# the target cluster and ops-api calls. Sourced, never executed. Callers set
# BIN_DIR, REPO_ROOT and CONTEXT where noted.

CLUSTER_NAME="${CLUSTER_NAME:-hail}"

# What reset and the end-to-end suites run against. up and down work on the
# kind cluster $CLUSTER_NAME only.
export KUBE_CONTEXT="${KUBE_CONTEXT:-kind-$CLUSTER_NAME}"
export APP_NS="${APP_NS:-rideshare}"
export INFRA_NS="${INFRA_NS:-rideshare-infra}"
export PUBLIC_URL="${PUBLIC_URL:-http://localhost:8080}"

# require_target
# Fails unless kubectl knows $KUBE_CONTEXT, then names what the caller is
# about to change.
require_target() {
  if ! kubectl config get-contexts "$KUBE_CONTEXT" >/dev/null 2>&1; then
    echo "ERROR: no kubectl context named \"$KUBE_CONTEXT\"." >&2
    return 1
  fi
  echo "Target: context $KUBE_CONTEXT, public URL $PUBLIC_URL"
}

# detect_kind_provider
# Honors a caller-set KIND_EXPERIMENTAL_PROVIDER as-is (e.g. set by the
# Makefile or a CI environment). Otherwise auto-detects: if the `docker` CLI
# on this host is actually talking to a podman machine's Docker-compatible
# socket (common on macOS podman setups), kind's default "docker" provider
# fails to create nodes ("requires setting systemd property Delegate=yes"),
# so select the podman provider instead. Plain Docker hosts are left on
# kind's default. Exports KIND_EXPERIMENTAL_PROVIDER and sets CONTAINER_CLI
# to whichever CLI that provider actually drives, for callers that need to
# inspect kind's node containers directly.
detect_kind_provider() {
  if [[ -z "${KIND_EXPERIMENTAL_PROVIDER:-}" ]]; then
    # Capture into a variable rather than piping into grep: under
    # `pipefail`, `docker version | grep -q ...` can make the pipeline exit
    # non-zero even on a match, because grep -q can exit (and close its
    # stdin) before `docker version` finishes writing, which kills docker
    # with SIGPIPE and pipefail reports that exit status instead.
    local docker_info
    docker_info="$(docker version 2>/dev/null || true)"
    if [[ "$docker_info" == *"Podman Engine"* ]]; then
      KIND_EXPERIMENTAL_PROVIDER=podman
    fi
  fi
  export KIND_EXPERIMENTAL_PROVIDER
  if [[ "${KIND_EXPERIMENTAL_PROVIDER:-}" == "podman" ]]; then
    CONTAINER_CLI=podman
  else
    CONTAINER_CLI=docker
  fi
}

# install_go_tool PACKAGE VERSION VERSION_ARGS...
# Installs PACKAGE@VERSION into $BIN_DIR unless the binary there already
# reports VERSION when run with VERSION_ARGS.
install_go_tool() {
  local package="$1" version="$2" name="${1##*/}" have
  shift 2
  have="$("$BIN_DIR/$name" "$@" 2>/dev/null || true)"
  if [[ "$have" == "${version#v}" ]]; then
    echo "$name $version already installed in $BIN_DIR"
    return
  fi
  echo "Installing $name $version into $BIN_DIR..."
  GOBIN="$BIN_DIR" go install "$package@$version"
}

install_ko() {
  install_go_tool github.com/google/ko "$KO_VERSION" version
}

install_golangci_lint() {
  install_go_tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint "$GOLANGCI_LINT_VERSION" version --short
}

go_arch() {
  case "$(uname -m)" in
    arm64|aarch64) echo "arm64" ;;
    x86_64|amd64) echo "amd64" ;;
    *) echo "unsupported arch for ko build: $(uname -m)" >&2; exit 1 ;;
  esac
}

# ensure_cluster
# Creates the kind cluster $CLUSTER_NAME from hack/kind.yaml with the pinned
# node image, or checks that an existing one uses that image. Needs
# REPO_ROOT and the versions.env variables.
ensure_cluster() {
  if kind get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
    # The runtime normalizes the image reference (adds a docker.io/ prefix,
    # drops the tag when a digest is present), so compare by digest only.
    local node="${CLUSTER_NAME}-control-plane" current_image
    current_image="$("$CONTAINER_CLI" inspect --format '{{.Config.Image}}' "$node" 2>/dev/null || true)"
    if [[ -z "$current_image" ]]; then
      echo "ERROR: kind cluster '$CLUSTER_NAME' exists but node container '$node' was not found via '$CONTAINER_CLI'." >&2
      return 1
    fi
    if [[ "${current_image##*@}" != "${KIND_NODE_IMAGE##*@}" ]]; then
      echo "ERROR: kind cluster '$CLUSTER_NAME' uses node image '$current_image', expected '$KIND_NODE_IMAGE'. Run 'make down' first." >&2
      return 1
    fi
    echo "kind cluster '$CLUSTER_NAME' already exists."
    return 0
  fi
  echo "Creating kind cluster '$CLUSTER_NAME' (node image: $KIND_NODE_IMAGE)..."
  kind create cluster --name "$CLUSTER_NAME" --image "$KIND_NODE_IMAGE" --config "$REPO_ROOT/hack/kind.yaml"
}

# require_git_clone
# Fails unless REPO_ROOT is a git checkout: the image tags and the check for
# stale images hash the files git knows.
require_git_clone() {
  if ! git -C "$REPO_ROOT" ls-files --error-unmatch hack/lib.sh >/dev/null 2>&1; then
    echo "ERROR: Hail must be built from a git clone, not a source archive." >&2
    return 1
  fi
}

# image_sources_hash
# Prints a hash of the working tree files the images are built from,
# committed or not. Docs, tests and the chart are left out, and so is the
# route tree, which `make web` generates. Needs REPO_ROOT.
image_sources_hash() (
  cd "$REPO_ROOT" || exit
  files="$(git -c core.quotePath=off ls-files --cached --others --exclude-standard -- \
    go.mod go.sum pkg services deploy/scenarios images web \
    ':!*.md' ':!*_test.go' ':!*/testdata/*' ':!pkg/testutil' ':!*.test.ts' ':!*.test.tsx' \
    ':!web/e2e' ':!web/src/test' ':!web/eslint.config.js' ':!web/src/routeTree.gen.ts' ':!*.DS_Store' \
    | LC_ALL=C sort -u | while IFS= read -r f; do if [[ -f "$f" ]]; then echo "$f"; fi; done)"
  {
    grep -E '^(OSRM|DEBIAN|BUSYBOX)_IMAGE=' deploy/platform/versions.env
    echo "$files"
    git hash-object --stdin-paths <<<"$files"
  } | git hash-object --stdin
)

# require_local_images
# Fails unless the cluster holds images from `make images` built from the
# current sources. Failing here beats waiting out helm's timeout on
# ImagePullBackOff. Needs REPO_ROOT.
require_local_images() {
  require_git_clone || return
  # Captured first: grep -q under pipefail can SIGPIPE the writer.
  local node_images
  node_images="$("$CONTAINER_CLI" exec "${CLUSTER_NAME}-worker" crictl images 2>/dev/null || true)"
  if [[ "$node_images" != *"kind.local/hail-trip-service"* ]]; then
    echo "ERROR: no kind.local images in cluster '$CLUSTER_NAME'. Run 'make images' first." >&2
    return 1
  fi
  if [[ "$(cat "$REPO_ROOT/bin/.image-sources" 2>/dev/null)" != "$(image_sources_hash)" ]]; then
    echo "ERROR: Images are older than the source. Run 'make images' first." >&2
    return 1
  fi
}

# chart_version TAG
# Prints the version of the published chart for image tag TAG. Chart versions
# must be semver. Main builds are 0.0.0 pre-releases, which sort below every
# release.
chart_version() {
  case "$1" in
    v*) echo "${1#v}" ;;
    sha-*) echo "0.0.0-$1" ;;
    *)
      echo "ERROR: \"$1\" is not a published version. Use a release such as v0.1.0, or sha-<12 digits of a main commit>." >&2
      return 1
      ;;
  esac
}

# check_realm_claim KEYCLOAK_URL USER PASSWORD CLAIM
# Fails unless a hail-e2e direct-grant token for USER carries CLAIM. Keycloak
# imports the realm only when it does not exist, so an upgraded cluster keeps
# the realm from an older chart and the gateway rejects its tokens. The
# password goes over stdin and the token is never printed.
check_realm_claim() {
  local url="$1" user="$2" password="$3" claim="$4" response status token payload claims
  local fresh="Run 'make down && make up' for a fresh realm import."
  if ! response="$(printf '%s' "$password" | curl -sS --retry 5 --retry-connrefused --retry-delay 2 \
    -w '\n%{http_code}' \
    -d grant_type=password -d client_id=hail-e2e \
    --data-urlencode "username=$user" --data-urlencode "password@-" \
    "$url/realms/hail/protocol/openid-connect/token")"; then
    echo "ERROR: could not reach Keycloak at $url to check the hail realm." >&2
    return 1
  fi
  status="${response##*$'\n'}"
  if [[ "$status" != "200" ]]; then
    echo "ERROR: Keycloak refused a hail-e2e token for '$user' (HTTP $status); the hail realm may predate this chart. $fresh" >&2
    return 1
  fi
  token="$(printf '%s' "${response%$'\n'*}" | sed -n 's/.*"access_token":"\([^"]*\)".*/\1/p')"
  payload="${token#*.}"
  payload="$(printf '%s' "${payload%%.*}" | tr '_-' '/+')"
  case $(( ${#payload} % 4 )) in
    2) payload+="==" ;;
    3) payload+="=" ;;
  esac
  claims="$(printf '%s' "$payload" | base64 -d 2>/dev/null || true)"
  if [[ "$claims" != *"\"$claim\":"* ]]; then
    echo "ERROR: tokens from the hail realm lack the '$claim' claim the gateway requires, so every signed-in request gets 403; the realm predates this chart. $fresh" >&2
    return 1
  fi
}

# service_request NAMESPACE SERVICE METHOD PATH OUT
# Sends METHOD PATH to port 80 of a Service through a short-lived
# port-forward, writes the response body to OUT and prints the HTTP status
# (000 when unreachable). Needs CONTEXT.
service_request() {
  local ns="$1" svc="$2" method="$3" path="$4" out="$5" pf_log pf_pid port="" status
  pf_log="$(mktemp)"
  # Port 0 lets kubectl pick a free local port, read back from its output.
  kubectl --context "$CONTEXT" -n "$ns" port-forward "svc/$svc" :80 >"$pf_log" 2>&1 &
  pf_pid=$!
  for _ in $(seq 1 100); do
    port="$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$pf_log" | head -n 1)"
    [[ -n "$port" ]] && break
    kill -0 "$pf_pid" 2>/dev/null || break
    sleep 0.1
  done
  if [[ -z "$port" ]]; then
    echo "ERROR: port-forward to svc/$svc failed:" >&2
    cat "$pf_log" >&2
    status=000
  else
    status="$(curl -sS -o "$out" -w '%{http_code}' -X "$method" --max-time 90 "http://127.0.0.1:${port}${path}")" || status=000
  fi
  kill "$pf_pid" 2>/dev/null || true
  wait "$pf_pid" 2>/dev/null || true
  rm -f "$pf_log"
  echo "$status"
}

# ops_api_request METHOD PATH OUT
# service_request to ops-api, which no route exposes without the ops role.
ops_api_request() {
  service_request "$APP_NS" ops-api "$@"
}

# prune_node_images TAG
# Removes superseded kind.local/hail-* images from every node of
# $CLUSTER_NAME; each `make images` adds about 0.5 GB that nothing else
# deletes. An image is superseded when all its names are kind.local/hail-*,
# none is tagged TAG, the node holds TAG of the same repository and no
# running container uses it. Failures only warn.
prune_node_images() {
  local tag="$1" nodes node
  [[ "$tag" == dev ]] && return 0
  if ! nodes="$(kind get nodes --name "$CLUSTER_NAME" 2>/dev/null)"; then
    echo "WARNING: could not list the nodes of '$CLUSTER_NAME'; superseded images are kept." >&2
    return 0
  fi
  for node in $nodes; do
    "$CONTAINER_CLI" exec -i "$node" bash -s "$tag" <<'NODE' || echo "WARNING: could not remove every superseded image from $node." >&2
set -euo pipefail
ids="$({ crictl ps -o json; crictl images -o json; } | jq -rs --arg tag "$1" '
  [.[0].containers[] | .imageRef, .imageId, .image.image] as $running
  | [.[1].images[].repoTags[]] as $tags
  | .[1].images[]
  | (.repoTags + .repoDigests) as $names
  | select($names != [] and all($names[]; startswith("kind.local/hail-")))
  | select(all($names[]; sub("[:@].*"; "") + ":" + $tag | IN($tags[])))
  | select(any(.id, $names[]; IN($running[]) or endswith(":" + $tag)) | not)
  | .id')"
[[ -z "$ids" ]] && exit 0
# shellcheck disable=SC2086
crictl rmi $ids >/dev/null
echo "Removed $(wc -w <<<"$ids") superseded images from $HOSTNAME."
NODE
  done
}
