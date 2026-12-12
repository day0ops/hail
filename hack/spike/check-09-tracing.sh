#!/usr/bin/env bash
# Asserts item 9 of the spike gate: the mesh (not app code) produces the
# spans. Applies hack/spike/manifests/tracing.yaml (Jaeger, the mesh-wide
# Telemetry resource, kgateway's own ListenerPolicy), asserts, then deletes
# everything it created on exit so the checks stay independent. The
# meshConfig.extensionProviders entry these resources depend on lives in
# hack/spike/up.sh instead (see that file), since it has to survive a fresh
# `make spike-up`. Takes no arguments. Prints one PASS/FAIL line per
# assertion and exits non-zero if any assertion fails.
#
# relay only ever copies an inbound traceparent/tracestate onto its outbound
# call (hack/spike/relay/main.go); it never starts or forces a trace. So a
# request chained localhost:8080/hop -> relay -> relay -> echo, carrying a
# fixed traceparent, reads as one trace with a span from kgateway (the
# spike-gw ingress hop) and a waypoint span for each of the relay and echo
# destinations -- if the mesh, not the app, is what's actually tracing it.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

KCTX=(--context "$KUBECTL_CONTEXT")
WORKDIR="$(mktemp -d)"
SUBSTITUTED_MANIFEST="$WORKDIR/tracing.yaml"
JAEGER_URL="http://jaeger.spike-observability.svc.cluster.local:16686"
CURL_MAX_TIME=5

cleanup() {
  if ! kubectl "${KCTX[@]}" delete -f "$SUBSTITUTED_MANIFEST" --ignore-not-found >/dev/null 2>&1; then
    echo "warning: cleanup failed to delete $SUBSTITUTED_MANIFEST" >&2
  fi
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

# -------------------- wait out any leftover run --------------------
kubectl "${KCTX[@]}" delete namespace spike-observability --ignore-not-found >/dev/null 2>&1
namespace_gone() {
  ! kubectl "${KCTX[@]}" get namespace spike-observability -o name 2>/dev/null | grep -q .
}
if ! wait_for 30 namespace_gone; then
  fail "spike-observability namespace from an earlier run was still present after 30s"
  exit "$SPIKE_FAILED"
fi

# -------------------- apply the manifest --------------------
sed "s#JAEGER_IMAGE_PLACEHOLDER#cr.jaegertracing.io/jaegertracing/jaeger:${JAEGER_VERSION}#" \
  "$SCRIPT_DIR/manifests/tracing.yaml" > "$SUBSTITUTED_MANIFEST"

apply_out=$(kubectl "${KCTX[@]}" apply -f "$SUBSTITUTED_MANIFEST" 2>&1) || {
  echo "error: kubectl apply -f $SUBSTITUTED_MANIFEST failed:" >&2
  echo "$apply_out" >&2
  exit 1
}
kubectl "${KCTX[@]}" -n spike-observability rollout status deploy/jaeger --timeout=120s >/dev/null

# -------------------- helpers --------------------
# send_hop <traceparent>
# Sends the three-hop chain (kgateway -> relay -> relay -> echo) from the
# host, the same way check-01/check-workloads hit localhost:8080 directly
# (it's the kind NodePort, reachable without an in-mesh client). Sets
# $hop_status. relay's own query-string parsing (net/url splits each
# "key=value" pair on its first "=", and there's no "&" anywhere in this
# URL) happens to need no percent-encoding of the nested next=; confirmed
# against a live relay before writing this.
send_hop() {
  local traceparent="$1"
  hop_status=$(curl -s -o /dev/null -w '%{http_code}' --max-time "$CURL_MAX_TIME" \
    "http://localhost:8080/hop?next=http://relay.spike-app/hop?next=http://echo.spike-app" \
    -H "traceparent: ${traceparent}" 2>/dev/null)
}

# query_trace <trace-id>
# Fetches Jaeger's own trace-by-id API from inside the mesh (Jaeger has no
# NodePort), via the spike-app curl client.
query_trace() {
  in_client spike-app curl -s --max-time "$CURL_MAX_TIME" "${JAEGER_URL}/api/traces/$1" 2>/dev/null
}

# trace_has_data <trace-json>
trace_has_data() {
  python3 -I -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d.get("data") else 1)' <<<"$1"
}

# analyze_trace <trace-json>
# Prints kgw=0|1, wp_relay=0|1, wp_echo=0|1: whether the trace has a span
# from a process named like spike-gw (the kgateway Gateway pod), and a
# waypoint span (node_id starting "waypoint") for each of the relay/echo
# destination processes.
analyze_trace() {
  python3 -I -c '
import json, sys
d = json.load(sys.stdin)
if not d.get("data"):
    print("kgw=0\nwp_relay=0\nwp_echo=0")
    sys.exit(0)
trace = d["data"][0]
processes = trace["processes"]
kgw = any("spike-gw" in p["serviceName"] for p in processes.values())
def waypoint_span_for(substr):
    for s in trace["spans"]:
        proc = processes.get(s["processID"], {})
        tags = {t["key"]: t.get("value") for t in s.get("tags", [])}
        if substr in proc.get("serviceName", "") and str(tags.get("node_id", "")).startswith("waypoint"):
            return True
    return False
wp_relay = int(waypoint_span_for("relay"))
wp_echo = int(waypoint_span_for("echo"))
print(f"kgw={int(kgw)}")
print(f"wp_relay={wp_relay}")
print(f"wp_echo={wp_echo}")
' <<<"$1"
}

# -------------------- positive case: sampled (01) --------------------
trace_id_sampled=$(openssl rand -hex 16)
parent_id=$(openssl rand -hex 8)
traceparent_sampled="00-${trace_id_sampled}-${parent_id}-01"

send_hop "$traceparent_sampled"
if [[ "$hop_status" == "200" ]]; then
  pass "sampled (01) /hop chain (kgateway -> relay -> relay -> echo) returned 200"
else
  fail "sampled (01) /hop chain returned $hop_status (want 200); tracing assertions below can't be trusted without this"
fi

sampled_trace_json=""
# Polls until the trace shows spans from all three sources, not just until
# it exists: kgateway's ListenerPolicy and the mesh's Telemetry resource
# propagate independently, so a trace can appear (from the waypoint spans
# alone) before kgateway has picked up its own tracing config. Resending the
# same traceparent each iteration means a later, fully-propagated attempt
# can still land under this same trace id.
trace_sampled_complete() {
  send_hop "$traceparent_sampled"
  local out
  out=$(query_trace "$trace_id_sampled")
  trace_has_data "$out" || return 1
  eval "$(analyze_trace "$out")"
  sampled_trace_json="$out"
  # kgw, wp_relay and wp_echo come from the eval above.
  # shellcheck disable=SC2154
  [[ "$kgw" == "1" && "$wp_relay" == "1" && "$wp_echo" == "1" ]]
}
wait_for 30 trace_sampled_complete

# Reads back whatever the last poll saw (complete or not): if it never fully
# converged, this still has real evidence for each of the three assertions
# below to pass or fail on, rather than aborting with none.
if [[ -z "$sampled_trace_json" ]]; then
  fail "trace $trace_id_sampled for the sampled (01) /hop chain never appeared in Jaeger within 30s"
  exit "$SPIKE_FAILED"
fi
eval "$(analyze_trace "$sampled_trace_json")"

if [[ "$kgw" == "1" ]]; then
  pass "trace $trace_id_sampled has a span from kgateway (process name containing spike-gw)"
else
  fail "trace $trace_id_sampled has no span from kgateway (no process name containing spike-gw)"
fi
if [[ "$wp_relay" == "1" ]]; then
  pass "trace $trace_id_sampled has a waypoint span (node_id starting waypoint) for the relay hop"
else
  fail "trace $trace_id_sampled has no waypoint span for the relay hop"
fi
if [[ "$wp_echo" == "1" ]]; then
  pass "trace $trace_id_sampled has a waypoint span (node_id starting waypoint) for the echo hop"
else
  fail "trace $trace_id_sampled has no waypoint span for the echo hop"
fi

# -------------------- negative case: unsampled (00) --------------------
trace_id_unsampled=$(openssl rand -hex 16)
parent_id2=$(openssl rand -hex 8)
traceparent_unsampled="00-${trace_id_unsampled}-${parent_id2}-00"

send_hop "$traceparent_unsampled"
if [[ "$hop_status" == "200" ]]; then
  pass "unsampled (00) /hop chain returned 200"
else
  fail "unsampled (00) /hop chain returned $hop_status (want 200)"
fi

# A bounded 10s poll (not a fixed sleep): exits the moment a trace shows up
# (so an override is caught promptly, not just after the window), but if it
# never shows, waits out the full 10s before concluding absence.
unsampled_found=0
deadline=$(( $(date +%s) + 10 ))
while true; do
  out=$(query_trace "$trace_id_unsampled")
  if trace_has_data "$out"; then
    unsampled_found=1
    unsampled_trace_json="$out"
    break
  fi
  (( $(date +%s) >= deadline )) && break
  sleep 2
done

if (( unsampled_found == 0 )); then
  pass "unsampled (00) /hop chain: no trace for $trace_id_unsampled in Jaeger after a bounded 10s poll (the sampled flag was honoured)"
else
  fail "unsampled (00) /hop chain: Jaeger DOES have a trace for $trace_id_unsampled -- the sampled flag was overridden (100% Telemetry/ListenerPolicy sampling forced it); see the trace below"
  echo "$unsampled_trace_json" >&2
fi

# Negative control: the earlier sampled trace must still be there, so "no
# trace" above can't just mean Jaeger is unreachable or stopped ingesting.
reconfirm=$(query_trace "$trace_id_sampled")
if trace_has_data "$reconfirm"; then
  pass "negative control: the earlier sampled trace ($trace_id_sampled) is still found in Jaeger, so Jaeger itself is reachable and still ingesting"
else
  fail "negative control: the earlier sampled trace ($trace_id_sampled) is no longer found in Jaeger -- the unsampled case's 'no trace' result above can't be trusted"
fi

exit "$SPIKE_FAILED"
