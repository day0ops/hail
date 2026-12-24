#!/usr/bin/env bash
# Cuts the kind nodes off from the internet, then runs `make up`, `make e2e`
# and `make e2e-ui`, and always lifts the block. Only the nodes and their pods
# are cut off, not this computer. `offline-check.sh unblock` lifts a block left
# by a run that was killed.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"
require_target
if [[ "$KUBE_CONTEXT" != "kind-$CLUSTER_NAME" ]]; then
  echo "ERROR: the offline check works on the kind cluster only, not on \"$KUBE_CONTEXT\"." >&2
  exit 1
fi
CONTEXT="$KUBE_CONTEXT"
detect_kind_provider

nodes="$(kind get nodes --name "$CLUSTER_NAME" 2>/dev/null)"
if [[ -z "$nodes" ]]; then
  echo "ERROR: kind cluster '$CLUSTER_NAME' has no nodes." >&2
  exit 1
fi

# on_nodes ACTION runs block, unblock or count in every node. It tries every
# node even when one fails.
on_nodes() {
  local node rc=0
  for node in $nodes; do
    "$CONTAINER_CLI" exec -i "$node" bash -s "$1" <<'NODE' || rc=1
set -euo pipefail
chain=HAIL-OFFLINE

# Prints the usable iptables commands. A node can lack IPv6.
families() {
  echo iptables
  if ip6tables -w -S >/dev/null 2>&1; then echo ip6tables; fi
}

unblock() {
  local ipt hook rules
  for ipt in $(families); do
    for hook in OUTPUT FORWARD; do
      while "$ipt" -w -D "$hook" -j "$chain" 2>/dev/null; do :; done
    done
    "$ipt" -w -F "$chain" 2>/dev/null || true
    "$ipt" -w -X "$chain" 2>/dev/null || true
    rules="$("$ipt" -w -S)"
    if [[ "$rules" == *"$chain"* ]]; then
      echo "ERROR: $HOSTNAME still has $ipt rules of $chain." >&2
      return 1
    fi
  done
}

block() {
  local ipt net nets
  for ipt in $(families); do
    "$ipt" -w -N "$chain"
    # Answers to callers outside, such as this computer's browser.
    "$ipt" -w -A "$chain" -m conntrack --ctdir REPLY -j RETURN
    if [[ "$ipt" == iptables ]]; then
      nets="127.0.0.0/8 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 169.254.0.0/16 224.0.0.0/4"
    else
      nets="::1/128 fc00::/7 fe80::/10 ff00::/8"
    fi
    for net in $nets; do
      "$ipt" -w -A "$chain" -d "$net" -j RETURN
    done
    "$ipt" -w -A "$chain" -j REJECT
    "$ipt" -w -I OUTPUT 1 -j "$chain"
    "$ipt" -w -I FORWARD 1 -j "$chain"
  done
  if timeout 5 bash -c '</dev/tcp/1.1.1.1/443' 2>/dev/null; then
    echo "ERROR: $HOSTNAME still reaches the internet." >&2
    return 1
  fi
}

count() {
  iptables -w -nvxL "$chain" | awk -v node="$HOSTNAME" '$3 == "REJECT" { print "  " node ": " $1 " packets rejected" }'
}

"$1"
NODE
  done
  return "$rc"
}

if [[ "${1:-}" == unblock ]]; then
  on_nodes unblock
  echo "The nodes can reach the internet again."
  exit
fi

body="$(mktemp)"

on_exit() {
  local rc=$?
  trap '' INT TERM HUP
  rm -f "$body"
  echo "Lifting the block..."
  on_nodes count || true
  if ! on_nodes unblock; then
    echo "ERROR: the block is still there. Run 'hack/offline-check.sh unblock'." >&2
    rc=1
  fi
  exit "$rc"
}

# A cold cache cannot fill offline, so the map tests would fail for that.
status="$(service_request "$INFRA_NS" tiles GET /state "$body")"
if [[ "$status" != 200 || "$(cat "$body")" != *'"warm"'* ]]; then
  echo "ERROR: the tile cache is not warm (HTTP $status: $(cat "$body"))." >&2
  rm -f "$body"
  exit 1
fi

trap on_exit EXIT
trap 'exit 130' INT TERM HUP
on_nodes unblock
echo "Cutting the kind nodes off from the internet..."
on_nodes block

cd "$REPO_ROOT"
make up
failed=""
for target in e2e e2e-ui; do
  make "$target" || failed+=" $target"
done
if [[ -n "$failed" ]]; then
  echo "ERROR: failed offline:$failed" >&2
  exit 1
fi
echo "make up, make e2e and make e2e-ui passed offline."
