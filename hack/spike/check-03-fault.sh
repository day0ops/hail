#!/usr/bin/env bash
# Asserts item 3 of the spike gate: the spike-app waypoint applies Istio
# VirtualService fault injection (abort and delay) to matching-v2 traffic.
# Applies hack/spike/manifests/fault.yaml, asserts, then deletes it on exit so
# the checks stay independent. Takes no arguments. Prints one PASS/FAIL line
# per assertion and exits non-zero if any assertion fails.
#
# Every abort assertion checks the response body for Envoy's own HTTPFault
# filter abort text ("fault filter abort"), so a 503 from some other cause
# (e.g. the unrelated matching-bad pod, or a host 503) can't pass as the
# fault filter firing.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")
MANIFEST="$SCRIPT_DIR/manifests/fault.yaml"
REQUEST_COUNT=20
PRIME_COUNT=5

cleanup() {
  if ! kubectl "${KCTX[@]}" delete -f "$MANIFEST" --ignore-not-found >/dev/null 2>&1; then
    echo "warning: cleanup failed to delete $MANIFEST" >&2
  fi
}
trap cleanup EXIT

kubectl "${KCTX[@]}" apply -f "$MANIFEST" >/dev/null

waypoint_ip=$(kubectl "${KCTX[@]}" -n spike-app get pod -l gateway.networking.k8s.io/gateway-name=waypoint \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
if [[ -z "$waypoint_ip" ]]; then
  fail "could not find the spike-app waypoint pod to scrape its metrics"
  exit "$SPIKE_FAILED"
fi

# scrape_metric_sum <fixed-string-grep-pattern>...
# Same pattern as check-01-ingress-waypoint.sh: sums istio_requests_total
# samples matching every given fixed-string grep pattern (AND), scraped from
# the waypoint's own :15020/stats/prometheus via the spike-app curl client.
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

ON_PATH_PATTERN='reporter="waypoint",source_workload="curl'
TO_MATCHING_V2_PATTERN='destination_service_name="matching-v2"'

# request <header-value>
# Issues one in-mesh request from the spike-app curl client to matching-v2,
# setting the x-fault-test header to <header-value> (or omitting it
# entirely if <header-value> is empty), and sets $status, $body and
# $time_total.
request() {
  local header_value="$1"
  local -a hdr=()
  [[ -n "$header_value" ]] && hdr=(-H "x-fault-test: $header_value")
  local out
  out=$(in_client spike-app curl -s -o - -w '\n%{http_code}\n%{time_total}' \
    "${hdr[@]}" \
    http://matching-v2.spike-app.svc.cluster.local/ 2>/dev/null)
  time_total="${out##*$'\n'}"
  out="${out%$'\n'"$time_total"}"
  status="${out##*$'\n'}"
  body="${out%$'\n'"$status"}"
}

# -------------------- prove the waypoint is on the path, before any L7 assertion --------------------
# Primes with PRIME_COUNT calls carrying no x-fault-test header, i.e. the
# manifest's default (unaffected) route, so the on-path proof doesn't depend
# on the fault rules it's meant to precede.
before_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_V2_PATTERN")
unaffected_failures=0
for _ in $(seq 1 "$PRIME_COUNT"); do
  request ""
  if [[ "$status" != "200" ]] || grep -qi 'fault filter abort' <<<"$body"; then
    unaffected_failures=$((unaffected_failures + 1))
  fi
done

on_path_caught_up() {
  local after
  after=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_V2_PATTERN")
  (( after - before_on_path >= PRIME_COUNT ))
}
wait_for 30 on_path_caught_up

after_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_V2_PATTERN")
delta_on_path=$(( after_on_path - before_on_path ))
if (( delta_on_path >= PRIME_COUNT )); then
  pass "waypoint is on the matching-v2 path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_MATCHING_V2_PATTERN}} increased by $delta_on_path (>= $PRIME_COUNT)"
else
  fail "waypoint is not on the matching-v2 path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_MATCHING_V2_PATTERN}} increased by only $delta_on_path (want >= $PRIME_COUNT)"
  # Every L7 assertion below depends on the waypoint actually being on this
  # path; without that proof they can't mean anything, so stop here.
  exit "$SPIKE_FAILED"
fi

# A call with no x-fault-test header hits the manifest's default route (no
# fault), so it must come back as a normal 200 -- proves the fault rules are
# scoped to the header match, not applied blanket to all matching-v2 traffic.
if (( unaffected_failures == 0 )); then
  pass "$PRIME_COUNT/$PRIME_COUNT calls to matching-v2 with no x-fault-test header returned 200 (unaffected by the fault rules)"
else
  fail "$unaffected_failures/$PRIME_COUNT calls to matching-v2 with no x-fault-test header were affected by the fault rules (want 0)"
fi

# fault_engaged
# Polls until the VirtualService is actually in effect, i.e. an abort request
# returns 503 with the fault filter's own abort body.
fault_engaged() {
  request abort
  [[ "$status" == "503" ]] && grep -qi 'fault filter abort' <<<"$body"
}
wait_for 30 fault_engaged

# -------------------- abort: 20 calls, all 503 fault filter abort --------------------
abort_failures=0
for _ in $(seq 1 "$REQUEST_COUNT"); do
  request abort
  if [[ "$status" != "503" ]] || ! grep -qi 'fault filter abort' <<<"$body"; then
    abort_failures=$((abort_failures + 1))
  fi
done

if (( abort_failures == 0 )); then
  pass "$REQUEST_COUNT/$REQUEST_COUNT calls to matching-v2 with x-fault-test: abort returned 503 (fault filter abort)"
else
  fail "$abort_failures/$REQUEST_COUNT calls to matching-v2 with x-fault-test: abort did not return 503 (fault filter abort)"
fi

# -------------------- delay: one call returns 200 but takes at least 12s --------------------
request delay
if [[ "$status" == "200" ]] && awk -v t="$time_total" 'BEGIN{exit !(t >= 12)}'; then
  pass "one call to matching-v2 with x-fault-test: delay returned 200 and took ${time_total}s (>= 12s)"
else
  fail "one call to matching-v2 with x-fault-test: delay returned $status and took ${time_total}s (want 200 and >= 12s)"
fi

exit "$SPIKE_FAILED"
