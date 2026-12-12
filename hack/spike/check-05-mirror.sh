#!/usr/bin/env bash
# Asserts item 5 of the spike gate: the spike-app waypoint mirrors pricing
# traffic to pricing-v2 without changing what the client sees. Applies
# hack/spike/manifests/mirror.yaml, asserts, then deletes it on exit so the
# checks stay independent. Takes no arguments. Prints one PASS/FAIL line per
# assertion and exits non-zero if any assertion fails.
#
# The mirror count comes from pricing-v2's own nginx access log (its
# container stdout), counted as a delta between before and after, not a
# cumulative total -- so a PASS can only come from requests actually
# delivered to pricing-v2 during this run, not leftover log lines from an
# earlier run or other traffic.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")
MANIFEST="$SCRIPT_DIR/manifests/mirror.yaml"
REQUEST_COUNT=30
PRIME_COUNT=5

cleanup() {
  if ! kubectl "${KCTX[@]}" delete -f "$MANIFEST" --ignore-not-found >/dev/null 2>&1; then
    echo "warning: cleanup failed to delete $MANIFEST" >&2
  fi
}
trap cleanup EXIT

waypoint_ip=$(kubectl "${KCTX[@]}" -n spike-app get pod -l gateway.networking.k8s.io/gateway-name=waypoint \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
pricing_v2_pod=$(kubectl "${KCTX[@]}" -n spike-app get pod -l app=pricing,version=v2 \
  -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
if [[ -z "$waypoint_ip" ]]; then
  fail "could not find the spike-app waypoint pod to scrape its metrics"
  exit "$SPIKE_FAILED"
fi
if [[ -z "$pricing_v2_pod" ]]; then
  fail "could not find the pricing-v2 pod to read its access log"
  exit "$SPIKE_FAILED"
fi

# scrape_metric_sum <fixed-string-grep-pattern>...
# Same pattern as check-01-ingress-waypoint.sh.
scrape_metric_sum() {
  local cmd=(in_client spike-app curl -s "http://${waypoint_ip}:15020/stats/prometheus")
  local out
  out=$("${cmd[@]}" 2>/dev/null | grep 'istio_requests_total{')
  local pattern
  for pattern in "$@"; do
    out=$(grep -F "$pattern" <<<"$out")
  done
  awk '{sum += $NF} END {print sum + 0}' <<<"$out"
}

# pricing_v2_request_count
# Counts "GET / HTTP" lines in pricing-v2's own nginx access log (its
# container stdout).
pricing_v2_request_count() {
  kubectl "${KCTX[@]}" -n spike-app logs "$pricing_v2_pod" 2>/dev/null | grep -c 'GET / HTTP'
}

ON_PATH_PATTERN='reporter="waypoint",source_workload="curl'
# destination_canonical_service, not destination_service_name: once the
# HTTPRoute below is in effect, the waypoint reports the resolved backend
# (pricing-v1 or, for the mirrored copy, pricing-v2) as destination_service_name,
# not the "pricing" hostname the client requested. destination_canonical_service
# stays "pricing" for both, so it's what actually identifies "this is pricing
# traffic" across that routing change.
TO_PRICING_PATTERN='destination_canonical_service="pricing"'

# -------------------- prove the waypoint is on the path, before any L7 assertion --------------------
# Primed and proved before the mirror HTTPRoute is even applied, so the
# on-path proof doesn't depend on the mirroring it's meant to precede.
before_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PRICING_PATTERN")
for _ in $(seq 1 "$PRIME_COUNT"); do
  in_client spike-app curl -s -o /dev/null http://pricing.spike-app.svc.cluster.local/ 2>/dev/null
done

on_path_caught_up() {
  local after
  after=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PRICING_PATTERN")
  (( after - before_on_path >= PRIME_COUNT ))
}
wait_for 30 on_path_caught_up

after_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PRICING_PATTERN")
delta_on_path=$(( after_on_path - before_on_path ))
if (( delta_on_path >= PRIME_COUNT )); then
  pass "waypoint is on the pricing path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_PRICING_PATTERN}} increased by $delta_on_path (>= $PRIME_COUNT)"
else
  fail "waypoint is not on the pricing path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_PRICING_PATTERN}} increased by only $delta_on_path (want >= $PRIME_COUNT)"
  # Every assertion below depends on the waypoint actually being on this
  # path; without that proof they can't mean anything, so stop here.
  exit "$SPIKE_FAILED"
fi

# -------------------- apply the mirror HTTPRoute --------------------
before_v2_log_count=$(pricing_v2_request_count)

kubectl "${KCTX[@]}" apply -f "$MANIFEST" >/dev/null

# mirror_engaged
# Polls until the HTTPRoute is actually in effect, i.e. pricing-v2's access
# log count has started moving.
mirror_engaged() {
  in_client spike-app curl -s -o /dev/null http://pricing.spike-app.svc.cluster.local/ 2>/dev/null
  local after
  after=$(pricing_v2_request_count)
  (( after > before_v2_log_count ))
}
wait_for 30 mirror_engaged

# -------------------- client: 30 calls, all VERSION: v1 --------------------
non_v1=0
for _ in $(seq 1 "$REQUEST_COUNT"); do
  header=$(in_client spike-app curl -sD - -o /dev/null http://pricing.spike-app.svc.cluster.local/ 2>/dev/null | tr -d '\r')
  grep -qi '^version: v1$' <<<"$header" || non_v1=$((non_v1 + 1))
done

if (( non_v1 == 0 )); then
  pass "$REQUEST_COUNT/$REQUEST_COUNT calls to pricing all returned VERSION: v1 (mirroring didn't change the client-visible response)"
else
  fail "$non_v1/$REQUEST_COUNT calls to pricing did not return VERSION: v1"
fi

# -------------------- pricing-v2 access log shows >= REQUEST_COUNT mirrored requests --------------------
# Polls rather than reading once: pricing-v2's log lines can lag the client
# response (the mirrored request is fire-and-forget from the waypoint), so a
# single read right after the request loop can undercount.
mirror_log_caught_up() {
  local after
  after=$(pricing_v2_request_count)
  (( after - before_v2_log_count >= REQUEST_COUNT ))
}
wait_for 30 mirror_log_caught_up

after_v2_log_count=$(pricing_v2_request_count)
delta_v2_log=$(( after_v2_log_count - before_v2_log_count ))
if (( delta_v2_log >= REQUEST_COUNT )); then
  pass "pricing-v2's own access log grew by $delta_v2_log mirrored requests (>= $REQUEST_COUNT)"
else
  fail "pricing-v2's own access log grew by only $delta_v2_log mirrored requests (want >= $REQUEST_COUNT)"
fi

exit "$SPIKE_FAILED"
