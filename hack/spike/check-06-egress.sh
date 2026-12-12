#!/usr/bin/env bash
# Asserts item 6 of the spike gate: the payment service's calls to an
# external payment provider go out through an egress waypoint, which
# originates TLS on the client's behalf, and a rogue workload can't
# exfiltrate around it. Applies hack/spike/manifests/egress.yaml (self-signed
# CA and stub TLS Secrets generated fresh by this script with openssl, never
# committed), asserts, then deletes everything it created on exit so the
# checks stay independent. Takes no arguments. Prints one PASS/FAIL line per
# assertion and exits non-zero if any assertion fails.
#
# Three phases, in order:
#   open   -- no AuthorizationPolicy yet: spike-app and spike-rogue can both
#             reach their respective stub through the egress waypoint.
#   locked -- an AuthorizationPolicy on the egress waypoint restricts
#             api.paystub.example to the spike-app client's identity only.
#   bypass -- a Kubernetes NetworkPolicy in spike-external (not an Istio
#             AuthorizationPolicy: spike-external is deliberately not
#             ambient-enrolled) blocks a direct pod-IP connection that skips
#             the ServiceEntry/waypoint path entirely. Proven with both a
#             negative control (succeeds with the NetworkPolicy removed) and
#             the enforcement itself, so a PASS can't come from the stub
#             being unreachable for some unrelated reason.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

KCTX=(--context "$KUBECTL_CONTEXT")
# Named WORKDIR, not TMPDIR: this script's own child processes (openssl,
# kubectl) would otherwise see a TMPDIR= override pointed at a directory
# this script deletes on exit.
WORKDIR="$(mktemp -d)"
SUBSTITUTED_MANIFEST="$WORKDIR/egress.yaml"
REQUEST_COUNT=20
PRIME_COUNT=5
CURL_MAX_TIME=5

cleanup() {
  local ok=0
  kubectl "${KCTX[@]}" delete authorizationpolicy egress-allow-spike-app -n spike-egress --ignore-not-found >/dev/null 2>&1 || ok=1
  kubectl "${KCTX[@]}" delete -f "$SUBSTITUTED_MANIFEST" --ignore-not-found >/dev/null 2>&1 || ok=1
  rm -rf "$WORKDIR"
  if (( ok != 0 )); then
    echo "warning: cleanup failed to delete one or more egress check resources" >&2
  fi
}
trap cleanup EXIT

# -------------------- wait out any leftover run --------------------
# An earlier interrupted run can leave spike-egress/spike-external
# Terminating (or, if its own cleanup never ran, still Active). Either way,
# re-applying on top of them can collide, so clear them out and wait for
# them to actually be gone before this run applies anything.
kubectl "${KCTX[@]}" delete namespace spike-egress spike-external --ignore-not-found >/dev/null 2>&1
namespaces_gone() {
  ! kubectl "${KCTX[@]}" get namespace spike-egress spike-external -o name 2>/dev/null | grep -q .
}
if ! wait_for 30 namespaces_gone; then
  fail "spike-egress/spike-external namespace(s) from an earlier run were still present after 30s"
  exit "$SPIKE_FAILED"
fi

# -------------------- generate the self-signed CA and stub certs --------------------
# Deterministic per run, generated here with openssl rather than committed:
# the CA and server private keys never touch the repo. api-paystub and
# exfil each get their own leaf cert (CN/SAN matching the ServiceEntry host
# the egress waypoint will present as the TLS SNI), signed by the same CA,
# which is what the DestinationRules' credentialName trusts.
gen_cert() {
  local name="$1" san="$2"
  openssl genrsa -out "$WORKDIR/$name.key" 2048 >/dev/null 2>&1
  openssl req -new -key "$WORKDIR/$name.key" -out "$WORKDIR/$name.csr" -subj "/CN=$san" >/dev/null 2>&1
  echo "subjectAltName=DNS:$san" > "$WORKDIR/$name.ext"
  openssl x509 -req -in "$WORKDIR/$name.csr" -CA "$WORKDIR/ca.crt" -CAkey "$WORKDIR/ca.key" -CAcreateserial \
    -out "$WORKDIR/$name.crt" -days 3650 -sha256 -extfile "$WORKDIR/$name.ext" >/dev/null 2>&1
}

openssl genrsa -out "$WORKDIR/ca.key" 2048 >/dev/null 2>&1
openssl req -x509 -new -nodes -key "$WORKDIR/ca.key" -sha256 -days 3650 \
  -out "$WORKDIR/ca.crt" -subj "/CN=spike-egress-ca" >/dev/null 2>&1
gen_cert api-paystub api.paystub.example
gen_cert exfil exfil.example

# -------------------- apply the manifest, then the generated TLS material --------------------
# Every apply below is checked explicitly and fails loudly (rather than
# silently continuing, which `set -uo pipefail` alone would do): nothing
# downstream can mean anything if one of these didn't actually take.
sed "s#NGINX_IMAGE_PLACEHOLDER#${NGINX_IMAGE}#" "$SCRIPT_DIR/manifests/egress.yaml" > "$SUBSTITUTED_MANIFEST"

apply_out=$(kubectl "${KCTX[@]}" apply -f "$SUBSTITUTED_MANIFEST" 2>&1) || {
  echo "error: kubectl apply -f $SUBSTITUTED_MANIFEST failed:" >&2
  echo "$apply_out" >&2
  exit 1
}

apply_out=$(kubectl "${KCTX[@]}" create secret generic egress-stub-ca -n spike-egress \
  --from-file=ca.crt="$WORKDIR/ca.crt" --dry-run=client -o yaml \
  | kubectl "${KCTX[@]}" apply -f - 2>&1) || {
  echo "error: applying the egress-stub-ca Secret failed:" >&2
  echo "$apply_out" >&2
  exit 1
}
apply_out=$(kubectl "${KCTX[@]}" create secret tls api-paystub-tls -n spike-external \
  --cert="$WORKDIR/api-paystub.crt" --key="$WORKDIR/api-paystub.key" --dry-run=client -o yaml \
  | kubectl "${KCTX[@]}" apply -f - 2>&1) || {
  echo "error: applying the api-paystub-tls Secret failed:" >&2
  echo "$apply_out" >&2
  exit 1
}
apply_out=$(kubectl "${KCTX[@]}" create secret tls exfil-tls -n spike-external \
  --cert="$WORKDIR/exfil.crt" --key="$WORKDIR/exfil.key" --dry-run=client -o yaml \
  | kubectl "${KCTX[@]}" apply -f - 2>&1) || {
  echo "error: applying the exfil-tls Secret failed:" >&2
  echo "$apply_out" >&2
  exit 1
}

kubectl "${KCTX[@]}" -n spike-egress rollout status deploy/egress-waypoint --timeout=120s >/dev/null
kubectl "${KCTX[@]}" -n spike-external rollout status deploy/api-paystub --timeout=120s >/dev/null
kubectl "${KCTX[@]}" -n spike-external rollout status deploy/exfil --timeout=120s >/dev/null

waypoint_ip=$(kubectl "${KCTX[@]}" -n spike-egress get pod -l gateway.networking.k8s.io/gateway-name=egress-waypoint \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
stub_pod_ip=$(kubectl "${KCTX[@]}" -n spike-external get pod -l app=api-paystub \
  -o jsonpath='{.items[0].status.podIP}' 2>/dev/null)
if [[ -z "$waypoint_ip" ]]; then
  fail "could not find the egress-waypoint pod to scrape its metrics"
  exit "$SPIKE_FAILED"
fi
if [[ -z "$stub_pod_ip" ]]; then
  fail "could not find the api-paystub stub pod to test the NetworkPolicy bypass"
  exit "$SPIKE_FAILED"
fi

# scrape_metric_sum <fixed-string-grep-pattern>...
# Same pattern as check-01-ingress-waypoint.sh: sums istio_requests_total
# samples matching every given fixed-string grep pattern (AND), scraped from
# the egress waypoint's own :15020/stats/prometheus via the spike-app curl
# client.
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

# request <ns> <url>
# Issues one in-mesh request from <ns>'s curl client, setting $status, $body
# and $rc (curl's own exit code -- 28 is CURLE_OPERATION_TIMEDOUT, used by
# the bypass assertion below to tell a real network-level timeout apart from
# any other non-200). -k so a TLS peer verification failure (the bypass
# test's direct https:// call) never masquerades as a network-level block.
request() {
  local ns="$1" url="$2"
  local out
  out=$(in_client "$ns" curl -sk -o - -w '\n%{http_code}' --max-time "$CURL_MAX_TIME" "$url" 2>/dev/null)
  rc=$?
  status="${out##*$'\n'}"
  body="${out%$'\n'"$status"}"
}

# Every sample this check counts is scoped to reporter="waypoint" (the
# egress waypoint's own self-reported metrics) AND destination_service for
# the ServiceEntry host, so a PASS can only come from traffic that actually
# reached that host through this waypoint.
ON_PATH_PATTERN='reporter="waypoint"'
TO_PAYSTUB_PATTERN='destination_service="api.paystub.example"'

# -------------------- open: prove the egress waypoint is on the path, before any L7 assertion --------------------
before_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PAYSTUB_PATTERN")
for _ in $(seq 1 "$PRIME_COUNT"); do
  in_client spike-app curl -s -o /dev/null --max-time "$CURL_MAX_TIME" http://api.paystub.example/ 2>/dev/null
done

on_path_caught_up() {
  local after
  after=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PAYSTUB_PATTERN")
  (( after - before_on_path >= PRIME_COUNT ))
}
wait_for 30 on_path_caught_up

after_on_path=$(scrape_metric_sum "$ON_PATH_PATTERN" "$TO_PAYSTUB_PATTERN")
delta_on_path=$(( after_on_path - before_on_path ))
if (( delta_on_path >= PRIME_COUNT )); then
  pass "egress waypoint is on the path: istio_requests_total{${ON_PATH_PATTERN},${TO_PAYSTUB_PATTERN}} increased by $delta_on_path (>= $PRIME_COUNT)"
else
  fail "egress waypoint is not on the path: istio_requests_total{${ON_PATH_PATTERN},${TO_PAYSTUB_PATTERN}} increased by only $delta_on_path (want >= $PRIME_COUNT)"
  # Every assertion below depends on the egress waypoint actually being on
  # this path; without that proof they can't mean anything, so stop here.
  exit "$SPIKE_FAILED"
fi

# -------------------- open: spike-app -> paystub, spike-rogue -> exfil, both 200 --------------------
# Each 200 here is also the TLS origination proof: api-paystub/exfil serve
# only HTTPS (no plain-HTTP listener at all, see egress.yaml), the client
# sent plain http://, so a 200 can only have come from the waypoint
# originating TLS on the client's behalf.
app_open_failures=0
for _ in $(seq 1 "$REQUEST_COUNT"); do
  request spike-app http://api.paystub.example/
  [[ "$status" == "200" ]] || app_open_failures=$((app_open_failures + 1))
done
if (( app_open_failures == 0 )); then
  pass "open: $REQUEST_COUNT/$REQUEST_COUNT spike-app calls to api.paystub.example returned 200 (TLS originated at the waypoint)"
else
  fail "open: $app_open_failures/$REQUEST_COUNT spike-app calls to api.paystub.example did not return 200"
fi

rogue_open_failures=0
for _ in $(seq 1 "$REQUEST_COUNT"); do
  request spike-rogue http://exfil.example/
  [[ "$status" == "200" ]] || rogue_open_failures=$((rogue_open_failures + 1))
done
if (( rogue_open_failures == 0 )); then
  pass "open: $REQUEST_COUNT/$REQUEST_COUNT spike-rogue calls to exfil.example returned 200 (TLS originated at the waypoint)"
else
  fail "open: $rogue_open_failures/$REQUEST_COUNT spike-rogue calls to exfil.example did not return 200"
fi

# -------------------- locked: apply the AuthorizationPolicy, restricting api.paystub.example to spike-app's identity --------------------
apply_out=$(cat <<'EOF' | kubectl "${KCTX[@]}" apply -f - 2>&1
apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: egress-allow-spike-app
  namespace: spike-egress
spec:
  targetRefs:
    - kind: Gateway
      group: gateway.networking.k8s.io
      name: egress-waypoint
  action: ALLOW
  rules:
    - from:
        - source:
            principals:
              - "cluster.local/ns/spike-app/sa/curl"
      to:
        - operation:
            hosts:
              - "api.paystub.example"
EOF
) || {
  echo "error: applying the egress-allow-spike-app AuthorizationPolicy failed:" >&2
  echo "$apply_out" >&2
  exit 1
}

# locked_engaged
# Polls until the AuthorizationPolicy is actually in effect, i.e. the rogue
# client's request to api.paystub.example is rejected by the waypoint's own
# RBAC filter (Envoy's own "RBAC: access denied" body, not some other 403 or
# a ztunnel connection reset masquerading as one).
locked_engaged() {
  request spike-rogue http://api.paystub.example/
  [[ "$status" == "403" ]] && grep -qi 'RBAC: access denied' <<<"$body"
}
wait_for 30 locked_engaged

request spike-app http://api.paystub.example/
if [[ "$status" == "200" ]]; then
  pass "locked: spike-app call to api.paystub.example still returned 200 (its identity is allowed)"
else
  fail "locked: spike-app call to api.paystub.example returned $status (want 200)"
fi

request spike-rogue http://exfil.example/
if [[ "$status" == "403" ]] && grep -qi 'RBAC: access denied' <<<"$body"; then
  pass "locked: spike-rogue call to exfil.example returned 403 (RBAC: access denied)"
else
  fail "locked: spike-rogue call to exfil.example returned $status, body=[$body] (want 403, RBAC: access denied)"
fi

request spike-rogue http://api.paystub.example/
if [[ "$status" == "403" ]] && grep -qi 'RBAC: access denied' <<<"$body"; then
  pass "locked: spike-rogue call to api.paystub.example returned 403 (RBAC: access denied)"
else
  fail "locked: spike-rogue call to api.paystub.example returned $status, body=[$body] (want 403, RBAC: access denied)"
fi

# -------------------- bypass: NetworkPolicy blocks a direct pod-IP connection --------------------
# Negative control first: with the NetworkPolicy removed, the same direct
# pod-IP connection from spike-rogue must succeed -- otherwise a later
# timeout could just mean the stub is unreachable for some unrelated reason,
# not that the NetworkPolicy is what's blocking it.
kubectl "${KCTX[@]}" -n spike-external delete networkpolicy allow-only-egress-waypoint --ignore-not-found >/dev/null

negative_control_open() {
  request spike-rogue "https://${stub_pod_ip}/"
  [[ "$status" == "200" ]]
}
wait_for 30 negative_control_open
request spike-rogue "https://${stub_pod_ip}/"
if [[ "$status" == "200" ]]; then
  pass "bypass negative control: spike-rogue reaches api-paystub's pod IP directly (200) once the NetworkPolicy is removed"
else
  fail "bypass negative control: spike-rogue got $status reaching api-paystub's pod IP directly with the NetworkPolicy removed (want 200); the NetworkPolicy enforcement assertion below can't be trusted without this"
fi

# Restores the NetworkPolicy (re-applying the whole manifest is idempotent
# for everything else already in place).
apply_out=$(kubectl "${KCTX[@]}" apply -f "$SUBSTITUTED_MANIFEST" 2>&1) || {
  echo "error: re-applying $SUBSTITUTED_MANIFEST to restore the NetworkPolicy failed:" >&2
  echo "$apply_out" >&2
  exit 1
}

# bypass_blocked
# A real NetworkPolicy drop looks like curl giving up after the full
# --max-time with no response at all: exit 28 (CURLE_OPERATION_TIMEDOUT), or
# http_code 000 with the elapsed time at or past CURL_MAX_TIME. Anything
# else -- in particular any non-200 that shows up fast -- is not proof of
# the NetworkPolicy; it could just be a transient error while the CNI is
# still reprogramming. Sets $bypass_rc/$bypass_elapsed for the final
# assertion message below.
bypass_blocked() {
  local start
  start=$(date +%s)
  request spike-rogue "https://${stub_pod_ip}/"
  bypass_rc=$rc
  bypass_elapsed=$(( $(date +%s) - start ))
  (( bypass_rc == 28 )) || { [[ "$status" == "000" ]] && (( bypass_elapsed >= CURL_MAX_TIME )); }
}
wait_for 30 bypass_blocked

if (( bypass_rc == 28 )) || { [[ "$status" == "000" ]] && (( bypass_elapsed >= CURL_MAX_TIME )); }; then
  pass "bypass: spike-rogue's direct connection to api-paystub's pod IP timed out (curl exit $bypass_rc, status=${status:-<none>}, ${bypass_elapsed}s >= ${CURL_MAX_TIME}s) once the NetworkPolicy was restored"
else
  fail "bypass: spike-rogue's direct connection to api-paystub's pod IP returned status=${status:-<none>} (curl exit $bypass_rc) after ${bypass_elapsed}s -- want a timeout (curl exit 28, or status 000 at >= ${CURL_MAX_TIME}s)"
fi

exit "$SPIKE_FAILED"
