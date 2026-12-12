#!/usr/bin/env bash
# Asserts item 4 of the spike gate: the spike-app waypoint retries failed
# matching requests, and its outlier detection ejects the bad backend (not
# just "retries happen to mask the failures"). Measures three arms against
# matching's one always-503 pod: (1) no policy, (2) retries only (the
# HTTPRoute half of hack/spike/manifests/retries.yaml), (3) retries + outlier
# detection (the full manifest, adding the DestinationRule). Deletes the
# manifest on exit so the checks stay independent. Takes no arguments. Prints
# one PASS/FAIL line per assertion and exits non-zero if any assertion fails.
#
# Which API carries the retries: a Gateway API HTTPRoute attached to the
# matching Service (parentRefs kind: Service), from the experimental channel.
# Outlier detection has no Gateway API equivalent, so it's a DestinationRule
# regardless; see the comment in retries.yaml for the retryOn gap (HTTPRoute
# retry has no "reset" condition, only status codes) and for why the
# per-try timeout (backendRequest: 1s) is checked in the waypoint's own route
# config below rather than exercised against a live slow backend: this
# spike's stand-in workloads (hack/spike/manifests/workloads.yaml) have no
# slow backend, and the one available way to fake one -- a VirtualService
# fault delay on the same "matching" host -- was tried and does not take
# effect once this check's HTTPRoute is attached to that host (confirmed on
# this cluster: the VirtualService is silently ignored, Gateway API wins).
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")
MANIFEST="$SCRIPT_DIR/manifests/retries.yaml"
REQUEST_COUNT=90
PRIME_COUNT=10

cleanup() {
  if ! kubectl "${KCTX[@]}" delete -f "$MANIFEST" --ignore-not-found >/dev/null 2>&1; then
    echo "warning: cleanup failed to delete $MANIFEST" >&2
  fi
}
trap cleanup EXIT

# Start from a clean slate: a prior run that was killed mid-way could leave
# the HTTPRoute/DestinationRule applied, which would make this run's
# "baseline" arm not actually be a baseline.
cleanup

waypoint_pod=$(kubectl "${KCTX[@]}" -n spike-app get pod -l gateway.networking.k8s.io/gateway-name=waypoint \
  -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
waypoint_ip=$(kubectl "${KCTX[@]}" -n spike-app get pod -l gateway.networking.k8s.io/gateway-name=waypoint \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
if [[ -z "$waypoint_ip" || -z "$waypoint_pod" ]]; then
  fail "could not find the spike-app waypoint pod to scrape its metrics"
  exit "$SPIKE_FAILED"
fi

matching_bad_pod=$(kubectl "${KCTX[@]}" -n spike-app get pod -l app=matching,role=bad \
  -o jsonpath='{.items[0].metadata.name}' 2>/dev/null)
matching_bad_ip=$(kubectl "${KCTX[@]}" -n spike-app get pod -l app=matching,role=bad \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
if [[ -z "$matching_bad_pod" || -z "$matching_bad_ip" ]]; then
  fail "could not find the matching-bad pod"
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

ON_PATH_PATTERN='reporter="waypoint",source_workload="curl'
TO_MATCHING_PATTERN='destination_service_name="matching"'

# non_200_count
# Issues REQUEST_COUNT in-mesh requests to matching and echoes how many did
# not return 200.
non_200_count() {
  local failures=0
  for _ in $(seq 1 "$REQUEST_COUNT"); do
    local status
    status=$(in_client spike-app curl -s -o /dev/null -w '%{http_code}' http://matching.spike-app.svc.cluster.local/ 2>/dev/null)
    [[ "$status" == "200" ]] || failures=$((failures + 1))
  done
  echo "$failures"
}

# matching_bad_hit_count
# Counts "GET / HTTP" lines in matching-bad's own nginx access log (its
# container stdout) -- how many requests actually reached the bad backend,
# independent of what the client ultimately saw.
matching_bad_hit_count() {
  kubectl "${KCTX[@]}" -n spike-app logs "$matching_bad_pod" 2>/dev/null | grep -c 'GET / HTTP'
}

# bad_pod_ejected
# True if the waypoint's own Envoy reports matching-bad's endpoint as
# ejected by outlier detection (failedOutlierCheck), read via istioctl from
# the live proxy config -- not inferred from client-visible symptoms.
bad_pod_ejected() {
  istioctl proxy-config endpoints "$waypoint_pod" -n spike-app \
    --cluster "inbound-vip|80|http|matching.spike-app.svc.cluster.local" -o json 2>/dev/null \
    | python3 -I -c "
import json, sys
try:
    data = json.load(sys.stdin)
except Exception:
    sys.exit(1)
target = '$matching_bad_ip:8080'
for h in data[0].get('hostStatuses', []):
    eid = h.get('address', {}).get('envoyInternalAddress', {}).get('endpointId', '')
    if eid == target:
        sys.exit(0 if h.get('healthStatus', {}).get('failedOutlierCheck') else 1)
sys.exit(1)
"
}

# -------------------- prove the waypoint is on the path, before any L7 assertion --------------------
before_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_PATTERN")
for _ in $(seq 1 "$PRIME_COUNT"); do
  in_client spike-app curl -s -o /dev/null http://matching.spike-app.svc.cluster.local/ 2>/dev/null
done
on_path_caught_up() {
  local after
  after=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_PATTERN")
  (( after - before_on_path >= PRIME_COUNT ))
}
wait_for 30 on_path_caught_up

after_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_MATCHING_PATTERN")
delta_on_path=$(( after_on_path - before_on_path ))
if (( delta_on_path >= PRIME_COUNT )); then
  pass "waypoint is on the matching path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_MATCHING_PATTERN}} increased by $delta_on_path (>= $PRIME_COUNT)"
else
  fail "waypoint is not on the matching path: istio_requests_total{${ON_PATH_PATTERN}...\",${TO_MATCHING_PATTERN}} increased by only $delta_on_path (want >= $PRIME_COUNT)"
  # Every assertion below depends on the waypoint actually being on this
  # path; without that proof they can't mean anything, so stop here.
  exit "$SPIKE_FAILED"
fi

# -------------------- arm 1: no policy (baseline) --------------------
# Wait until a quick sample shows the unmitigated failure rate, so a rerun
# can't see a stale low baseline from outlier detection state that hasn't
# cleared yet after the previous run's cleanup.
no_policy_baseline_visible() {
  local failures=0
  for _ in $(seq 1 10); do
    local status
    status=$(in_client spike-app curl -s -o /dev/null -w '%{http_code}' http://matching.spike-app.svc.cluster.local/ 2>/dev/null)
    [[ "$status" == "200" ]] || failures=$((failures + 1))
  done
  (( failures >= 1 ))
}
wait_for 30 no_policy_baseline_visible

baseline_failures=$(non_200_count)
if (( baseline_failures >= 15 )); then
  pass "baseline (no retry/outlier policy): $baseline_failures/$REQUEST_COUNT calls to matching were non-200 (>= 15)"
else
  fail "baseline (no retry/outlier policy): only $baseline_failures/$REQUEST_COUNT calls to matching were non-200 (want >= 15)"
fi

# -------------------- arm 2: retries only (HTTPRoute, no DestinationRule) --------------------
# Applies only the HTTPRoute document (the manifest's first document, before
# its "---" separator), so outlier detection isn't in effect yet.
kubectl "${KCTX[@]}" apply -f - < <(sed -n '1,/^---$/{/^---$/d;p}' "$MANIFEST") >/dev/null

retries_only_accepted() {
  kubectl "${KCTX[@]}" -n spike-app get httproute matching-retries \
    -o jsonpath='{.status.parents[0].conditions[?(@.type=="Accepted")].status}' 2>/dev/null | grep -q True
}
wait_for 30 retries_only_accepted

before_bad_hits_retries_only=$(matching_bad_hit_count)
retries_only_failures=$(non_200_count)
after_bad_hits_retries_only=$(matching_bad_hit_count)
bad_hits_retries_only=$(( after_bad_hits_retries_only - before_bad_hits_retries_only ))

# Retries alone already mask almost all client-visible failures (3 attempts
# per call makes hitting the bad pod 3 times in a row unlikely), so this
# arm's PASS criterion is about matching-bad's own hit count, not the
# client-visible failure count: without outlier detection, matching-bad
# keeps getting roughly its 1-in-3 share of the 90 calls.
if (( bad_hits_retries_only >= 15 )); then
  pass "retries only (no outlier detection): matching-bad's own access log shows $bad_hits_retries_only/$REQUEST_COUNT hits (>= 15, i.e. still getting its ~1/3 share -- not ejected; $retries_only_failures/$REQUEST_COUNT calls were still client-visible non-200)"
else
  fail "retries only (no outlier detection): matching-bad's own access log shows only $bad_hits_retries_only/$REQUEST_COUNT hits (want >= 15 to show it wasn't ejected by this arm; $retries_only_failures/$REQUEST_COUNT calls were still client-visible non-200)"
fi

# -------------------- arm 3: retries + outlier detection (full manifest) --------------------
kubectl "${KCTX[@]}" apply -f "$MANIFEST" >/dev/null

policy_effective() {
  kubectl "${KCTX[@]}" -n spike-app get destinationrule matching-outlier >/dev/null 2>&1
}
wait_for 30 policy_effective

before_bad_hits_mitigated=$(matching_bad_hit_count)
mitigated_failures=$(non_200_count)
after_bad_hits_mitigated=$(matching_bad_hit_count)
bad_hits_mitigated=$(( after_bad_hits_mitigated - before_bad_hits_mitigated ))

if (( mitigated_failures <= 1 )); then
  pass "with retries (5xx, 3 attempts, 1s per-try timeout) and outlier detection (consecutive 5xx 3, 30s ejection): $mitigated_failures/$REQUEST_COUNT calls to matching were non-200 (<= 1)"
else
  fail "with retries and outlier detection: $mitigated_failures/$REQUEST_COUNT calls to matching were non-200 (want <= 1)"
fi

# Proves outlier detection -- not just retries -- is what's holding failures
# down: matching-bad's own hit count collapses relative to the retries-only
# arm (arm 2 above), consistent with being ejected after
# consecutive5xxErrors: 3.
if (( bad_hits_mitigated <= 5 )); then
  pass "with outlier detection: matching-bad's own access log shows only $bad_hits_mitigated/$REQUEST_COUNT hits (<= 5, vs $bad_hits_retries_only without outlier detection), i.e. it stopped receiving traffic"
else
  fail "with outlier detection: matching-bad's own access log still shows $bad_hits_mitigated/$REQUEST_COUNT hits (want <= 5, vs $bad_hits_retries_only without outlier detection) -- it does not look ejected"
fi

# Direct proof of ejection from the waypoint's own Envoy: matching-bad's
# endpoint is flagged failedOutlierCheck, read via istioctl, not inferred
# from client-visible symptoms.
wait_for 10 bad_pod_ejected
if bad_pod_ejected; then
  pass "waypoint's Envoy reports matching-bad's endpoint ($matching_bad_ip:8080) as ejected (failedOutlierCheck) by outlier detection"
else
  fail "waypoint's Envoy does not report matching-bad's endpoint ($matching_bad_ip:8080) as ejected by outlier detection"
fi

# -------------------- per-try timeout: configured, not exercised --------------------
# backendRequest: 1s on the HTTPRoute becomes perTryTimeout in the
# waypoint's own route config for matching (confirmed below via
# istioctl). This is NOT exercised against a live slow backend: this
# spike's workloads have no slow backend, and a VirtualService fault delay
# on the same "matching" host (the only cheap way to fake one) was tried
# and does not take effect once this HTTPRoute is attached to that host --
# confirmed on this cluster that Gateway API silently wins and the
# VirtualService is ignored. Recorded here as "configured, not exercised".
per_try_timeout_configured() {
  istioctl proxy-config routes "$waypoint_pod" -n spike-app --name "inbound-vip|80|http|matching.spike-app.svc.cluster.local" -o json 2>/dev/null \
    | grep -q '"perTryTimeout": "1s"'
}
if per_try_timeout_configured; then
  pass "backendRequest: 1s became perTryTimeout: 1s in the waypoint's route config for matching (configured; not exercised against a live slow backend -- see this check's header comment)"
else
  fail "backendRequest: 1s did not show up as perTryTimeout: 1s in the waypoint's route config for matching"
fi

exit "$SPIKE_FAILED"
