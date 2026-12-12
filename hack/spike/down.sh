#!/usr/bin/env bash
# Tears down the spike kind cluster. Idempotent: fine to run even if the
# cluster doesn't exist. Shared with up.sh so both agree on how the kind
# provider (docker vs podman) is selected.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

detect_kind_provider

if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER_NAME"; then
  echo "kind cluster '$CLUSTER_NAME' does not exist; nothing to do."
  exit 0
fi

kind delete cluster --name "$CLUSTER_NAME"
