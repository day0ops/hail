#!/usr/bin/env bash
# Usage: IMAGE_PATH=<registry path> hack/publish-chart.sh <tag>
# Packages the chart for the images tagged <tag> and pushes it to
# oci://$IMAGE_PATH/charts/hail. CI runs it, already logged in to the
# registry, once every image is published. Needs helm and yq v4
# (github.com/mikefarah/yq).
set -euo pipefail

TAG="${1:?usage: publish-chart.sh <tag>}"
: "${IMAGE_PATH:?set IMAGE_PATH to the registry path}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

# Chart versions must be semver. Main builds are 0.0.0 pre-releases, which
# sort below every release.
case "$TAG" in
  v*) version="${TAG#v}" ;;
  *) version="0.0.0-$TAG" ;;
esac

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cp -R "$REPO_ROOT/deploy/chart" "$tmp/chart"

# The data images are tagged by content, not by release.
DATA_TAG="$("$REPO_ROOT/hack/data-tag.sh")"
export DATA_TAG
yq -i '(.osrm.image.tag, .placesData.image.tag) = strenv(DATA_TAG)' "$tmp/chart/values.yaml"

helm package "$tmp/chart" --version "$version" --app-version "$TAG" --destination "$tmp"
helm push "$tmp/hail-$version.tgz" "oci://$IMAGE_PATH/charts"
