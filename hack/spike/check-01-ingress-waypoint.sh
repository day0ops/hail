#!/usr/bin/env bash
# Asserts item 1 of the spike gate: ingress traffic sent through kgateway's
# spike-gw Gateway at localhost:8080/echo is actually proxied through the
# spike-app waypoint before it reaches echo, not just getting a 200 from
# echo directly. Idempotent and read-only (echo has no state). Takes no
# arguments. Prints one PASS/FAIL line per assertion and exits non-zero if
# any assertion fails.
#
# The source workload is the Gateway's own Deployment, "spike-gw"
# (hack/spike/manifests/workloads.yaml), not "kgateway.*".
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

KCTX=(--context "$KUBECTL_CONTEXT")
REQUEST_COUNT=20
SOURCE_WORKLOAD_RE='spike-gw.*'
JWTGEN="$REPO_ROOT/bin/jwtgen"

if [[ ! -x "$JWTGEN" ]]; then
  echo "error: $JWTGEN not found or not executable; run hack/spike/images.sh (or make spike-workloads) first" >&2
  exit 1
fi

# /echo requires a valid rider JWT once hack/spike/manifests/ingress-jwt.yaml
# is applied (item 2's enforcement); without one, kgateway itself returns 401
# and the request never reaches the waypoint, which would make this check
# about item 1 fail for an unrelated reason.
rider_token=$("$JWTGEN" -sub rider-1 -tier beta)

waypoint_ip=$(kubectl "${KCTX[@]}" -n spike-app get pod -l gateway.networking.k8s.io/gateway-name=waypoint \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
if [[ -z "$waypoint_ip" ]]; then
  fail "could not find the spike-app waypoint pod to scrape its metrics"
  exit "$SPIKE_FAILED"
fi

# scrape_metric_sum <fixed-string-grep-pattern>...
# Sums the counter value of every istio_requests_total sample line matching
# every given fixed-string grep pattern (all required, i.e. logical AND),
# scraped from the waypoint's own :15020/stats/prometheus (reached from the
# spike-app curl client pod, since the waypoint's pod IP isn't routable from
# the host).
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

# Every sample this check counts is scoped to source_workload="spike-gw...,
# reporter="waypoint" so a PASS can only come from spike-gw's own traffic
# actually having gone through the waypoint, not some other workload's.
ON_PATH_PATTERN='reporter="waypoint",source_workload="spike-gw'
TO_ECHO_PATTERN='destination_service_name="echo"'

before_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN")
before_to_echo=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_ECHO_PATTERN")

for _ in $(seq 1 "$REQUEST_COUNT"); do
  curl -s -o /dev/null http://localhost:8080/echo -H "Authorization: Bearer $rider_token"
done

# Polls for config/stats propagation: the on-path counter reaching
# before_on_path + REQUEST_COUNT.
on_path_caught_up() {
  local after
  after=$(scrape_metric_sum "$ON_PATH_PATTERN")
  (( after - before_on_path >= REQUEST_COUNT ))
}
wait_for 30 on_path_caught_up

after_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN")
delta_on_path=$(( after_on_path - before_on_path ))
if (( delta_on_path >= REQUEST_COUNT )); then
  pass "waypoint is on the ingress path: istio_requests_total{reporter=\"waypoint\",source_workload=~\"${SOURCE_WORKLOAD_RE}\"} increased by $delta_on_path (>= $REQUEST_COUNT)"
else
  fail "waypoint is not on the ingress path: istio_requests_total{reporter=\"waypoint\",source_workload=~\"${SOURCE_WORKLOAD_RE}\"} increased by only $delta_on_path (want >= $REQUEST_COUNT)"
fi

after_to_echo=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_ECHO_PATTERN")
delta_to_echo=$(( after_to_echo - before_to_echo ))
if (( delta_to_echo >= REQUEST_COUNT )); then
  pass "istio_requests_total{reporter=\"waypoint\",source_workload=~\"${SOURCE_WORKLOAD_RE}\",destination_service_name=\"echo\"} increased by $delta_to_echo (>= $REQUEST_COUNT)"
else
  fail "istio_requests_total{reporter=\"waypoint\",source_workload=~\"${SOURCE_WORKLOAD_RE}\",destination_service_name=\"echo\"} increased by only $delta_to_echo (want >= $REQUEST_COUNT)"
fi

exit "$SPIKE_FAILED"
