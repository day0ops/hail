#!/usr/bin/env bash
# Resets the demo to a known state through ops-api's POST /reset (spec 10) and
# prints the timing of each step. Keeps guests and every non-guest ride.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"
require_target
CONTEXT="$KUBE_CONTEXT"

body="$(mktemp)"
trap 'rm -f "$body"' EXIT

echo "Resetting the demo..."
status="$(ops_api_request POST /reset "$body")"
if [[ "$status" != "200" ]]; then
  echo "ERROR: reset failed with HTTP $status:" >&2
  cat "$body" >&2
  echo >&2
  exit 1
fi

# The body is compact JSON: {"durationMs":N,"steps":[{"name":"...","durationMs":N},...]}.
grep -o '"name":"[^"]*","durationMs":[0-9]*' "$body" |
  sed 's/"name":"\([^"]*\)","durationMs":\([0-9]*\)/\1 \2/' |
  while read -r name ms; do
    printf '  %-20s %6s ms\n' "$name" "$ms"
  done
total="$(sed -n 's/^{"durationMs":\([0-9]*\),.*/\1/p' "$body")"
printf 'Reset done in %s ms.\n' "$total"
