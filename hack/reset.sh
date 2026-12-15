#!/usr/bin/env bash
# Resets the demo to a known state through ops-api's POST /reset (spec 10):
# port-forwards svc/ops-api, which no route exposes without the ops role,
# and prints each step's timing. Keeps guests and every non-guest ride.
set -euo pipefail

CLUSTER_NAME="${CLUSTER_NAME:-hail}"
CONTEXT="kind-${CLUSTER_NAME}"
APP_NS=rideshare

pf_log="$(mktemp)"
body="$(mktemp)"
pf_pid=""
cleanup() {
  if [[ -n "$pf_pid" ]]; then
    kill "$pf_pid" 2>/dev/null || true
    wait "$pf_pid" 2>/dev/null || true
  fi
  rm -f "$pf_log" "$body"
}
trap cleanup EXIT

# Port 0 lets kubectl pick a free local port, read back from its output.
kubectl --context "$CONTEXT" -n "$APP_NS" port-forward svc/ops-api :80 >"$pf_log" 2>&1 &
pf_pid=$!
port=""
for _ in $(seq 1 100); do
  port="$(sed -n 's/^Forwarding from 127\.0\.0\.1:\([0-9]*\) .*/\1/p' "$pf_log" | head -n 1)"
  [[ -n "$port" ]] && break
  if ! kill -0 "$pf_pid" 2>/dev/null; then
    echo "ERROR: port-forward to svc/ops-api exited:" >&2
    cat "$pf_log" >&2
    exit 1
  fi
  sleep 0.1
done
if [[ -z "$port" ]]; then
  echo "ERROR: port-forward to svc/ops-api not ready in 10s" >&2
  exit 1
fi

echo "Resetting the demo..."
status="$(curl -sS -o "$body" -w '%{http_code}' -X POST --max-time 90 "http://127.0.0.1:${port}/reset")"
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
