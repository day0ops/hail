#!/usr/bin/env bash
# Deletes the kind cluster. Safe to run when it does not exist.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"

detect_kind_provider
kind delete cluster --name "$CLUSTER_NAME"
