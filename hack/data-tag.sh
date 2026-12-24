#!/usr/bin/env bash
# Prints the tag of the hail-osrm and hail-places-data images: a hash of
# everything they are built from, so they are only rebuilt when it changes.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# shellcheck source=hack/lib.sh
source "$REPO_ROOT/hack/lib.sh"

require_git_clone
cd "$REPO_ROOT"

files="$(git ls-tree -r HEAD images)"
pins="$(grep -E '^(OSRM|DEBIAN|BUSYBOX)_IMAGE=' deploy/platform/versions.env)"
hash="$(printf '%s\n' "$files" "$pins" | git hash-object --stdin)"
echo "data-${hash:0:12}"
