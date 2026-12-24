#!/usr/bin/env bash
# Prints the tag of the hail-osrm and hail-places-data images: a hash of
# everything they are built from, so they are only rebuilt when it changes.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

files="$(git ls-tree -r HEAD images)"
pins="$(grep -E '^(OSRM|DEBIAN|BUSYBOX)_IMAGE=' deploy/platform/versions.env)"
hash="$(printf '%s\n' "$files" "$pins" | git hash-object --stdin)"
echo "data-${hash:0:12}"
