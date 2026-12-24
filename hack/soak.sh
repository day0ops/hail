#!/usr/bin/env bash
# Samples a running install once a minute for SOAK_MINUTES (default 60), one
# JSON line per sample in SOAK_FILE, then prints a verdict per criterion and
# fails if any failed. `soak.sh verdict FILE` judges a recorded file again,
# also one from a run that was stopped early.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=hack/lib.sh
source "$SCRIPT_DIR/lib.sh"

SAMPLE_EVERY=60
SOAK_MINUTES="${SOAK_MINUTES:-60}"
SOAK_NAMESPACES="${SOAK_NAMESPACES:-$APP_NS $INFRA_NS egress external rogue}"

# verdict FILE
# Prints a line per criterion. Fails if any criterion failed.
verdict() {
  local lines
  lines="$(jq -rs '
    def line(ok; name; detail): "\(if ok then "PASS" else "FAIL" end)  \(name): \(detail)";
    def mean: add / length;
    def minute: . / 60 | floor;
    def complete: .pods != null and .usage and .paidPerMinute != null and .preflight != null;
    def memory(from; to):
      [.[] | select(.pods != null and .t >= from and .t < to) | .pods[] | select(.memoryBytes != null)]
      | group_by(.uid) | map({key: .[0].uid, value: {pod: .[0].pod, bytes: (map(.memoryBytes) | mean)}}) | from_entries;

    . as $s
    | if length == 0 then "FAIL  samples: none recorded" else
      $s[-1].t as $end
      | [$s[] | select(.pods != null) | .pods] as $pods

      # One failed sample leaves 120 s between complete ones, two leave 180.
      | ([0] + [$s[] | select(complete) | .t] + [$end]) as $ts
      | ([range(1; $ts | length) as $i | $ts[$i] - $ts[$i - 1]] | max) as $gap
      | ([$s[] | select(complete)] | length) as $good
      | line($good > 0 and $gap <= 150; "samples"; "\($good) of \($s | length) complete over \($end | minute) min, longest gap \($gap) s (limit 150)"),

      (if $pods == [] then line(false; "restarts"; "pods never read") else
        ($pods[0] | map({key: .uid, value: .restarts}) | from_entries) as $first
        | ([$pods[][] | select($first[.uid] != null and .restarts > $first[.uid]) | .pod + " restarted"]
          + [$pods[][] | select($first[.uid] == null) | .pod + " is new"] | unique) as $bad
        | line($bad == []; "restarts"; if $bad == [] then "none in \($first | length) pods" else $bad | join(", ") end)
      end),

      # Each sample counts the 60 s before it, so 5 of them cover 5 minutes.
      ([$s[].t | select(. >= 240 or . == $end) | . as $to
        | select(any($s[]; .t > $to - 300 and .t <= $to and (.paidPerMinute // 0) > 0) | not) | minute] | unique) as $idle
      | line($idle == []; "trips"; if $idle == [] then "completed in every 5-minute window" else "none completed in the 5 minutes before minute \($idle | map(tostring) | join(", "))" end),

      ([$s[] | select(.preflight != null)]) as $pf
      | ([$pf[] | select(.preflight.ok | not) | "minute \(.t | minute): \(.preflight.failed | join("; "))"]) as $red
      | line($pf != [] and $red == []; "preflight"; if $pf == [] then "never read" elif $red == [] then "green in all \($pf | length) reads" else $red | join(", ") end),

      (if $end < 1800 then "SKIP  memory: needs a run of at least 30 minutes" else
        ($s | memory(600; 1200)) as $early
        | ($s | memory($end - 600; $end + 1)) as $late
        | [$late | to_entries[] | select($early[.key] != null) | {pod: .value.pod, growth: ((.value.bytes / $early[.key].bytes - 1) * 100)}] as $growth
        | ([$growth[] | select(.growth > 20)] | sort_by(-.growth)) as $bad
        | line($growth != [] and $bad == []; "memory";
            if $growth == [] then "never read"
            elif $bad == [] then ($growth | max_by(.growth) | "largest growth \(.growth | round)% (\(.pod)), limit 20%")
            else $bad | map("\(.pod) grew \(.growth | round)%") | join(", ") end)
      end),

      # A lower count means the ingress pod restarted from zero.
      ([$s[].ingress5xx | select(. != null)]) as $x
      | "INFO  ingress 5xx: " + (if $x == [] then "never read" else
          [range(1; $x | length) as $i | if $x[$i] >= $x[$i - 1] then $x[$i] - $x[$i - 1] else $x[$i] end] | add // 0 | tostring end)
    end' "$1")"
  echo "$lines"
  [[ "$lines" != *FAIL\ \ * ]]
}

kube() {
  kubectl --context "$CONTEXT" --request-timeout=20s "$@"
}

# read_pods prints every pod that no Job owns, with its restarts.
read_pods() {
  local ns out
  for ns in $SOAK_NAMESPACES; do
    out="$(kube -n "$ns" get pods -o json)" || return 1
    jq -c '.items[] | select((.metadata.ownerReferences // []) | all(.kind != "Job")) | {
      uid: .metadata.uid,
      pod: "\(.metadata.namespace)/\(.metadata.name)",
      restarts: ([.status.containerStatuses[]?, .status.initContainerStatuses[]? | .restartCount] | add // 0)
    }' <<<"$out" || return 1
  done | jq -sc .
}

# read_usage prints {"<namespace>/<pod>": {memoryBytes, cpuMillicores}} from
# USAGE_SOURCE. Both sources add up the containers' working sets, so they
# agree.
read_usage() {
  local ns nodes node out
  if [[ "$USAGE_SOURCE" == metrics ]]; then
    for ns in $SOAK_NAMESPACES; do
      out="$(kube get --raw "/apis/metrics.k8s.io/v1beta1/namespaces/$ns/pods")" || return 1
      jq -c 'def quantity: capture("^(?<n>[0-9.]+)(?<unit>[a-zA-Z]*)$") | (.n | tonumber)
          * {"": 1, n: 1e-9, u: 1e-6, m: 1e-3, k: 1e3, M: 1e6, G: 1e9, Ki: 1024, Mi: 1048576, Gi: 1073741824}[.unit];
        .items[] | {key: "\(.metadata.namespace)/\(.metadata.name)", value: {
          memoryBytes: ([.containers[].usage.memory | quantity] | add),
          cpuMillicores: ([.containers[].usage.cpu | quantity * 1000] | add)
        }}' <<<"$out" || return 1
    done | jq -sc from_entries
    return
  fi
  nodes="$(kube get nodes -o jsonpath='{.items[*].metadata.name}')" || return 1
  for node in $nodes; do
    out="$(kube get --raw "/api/v1/nodes/$node/proxy/stats/summary")" || return 1
    jq -c --arg namespaces "$SOAK_NAMESPACES" '($namespaces | split(" ")) as $ns
      | .pods[] | select(.podRef.namespace | IN($ns[])) | {key: "\(.podRef.namespace)/\(.podRef.name)", value: {
          memoryBytes: ([.containers[]?.memory.workingSetBytes | values] | add),
          cpuMillicores: ([.containers[]?.cpu.usageNanoCores | values / 1e6] | add)
        }}' <<<"$out" || return 1
  done | jq -sc from_entries
}

# read_ops PATH FILTER prints jq FILTER of ops-api's GET PATH.
read_ops() {
  local status
  status="$(ops_api_request GET "$1" "$body")" || return 1
  if [[ "$status" != 200 ]]; then
    echo "WARNING: GET $1 answered HTTP $status." >&2
    return 1
  fi
  jq -c "$2" "$body"
}

# read_ingress_5xx prints how many 5xx the ingress pods have answered since
# they started, one series per listener port.
read_ingress_5xx() {
  local pods pod
  pods="$(kube -n "$APP_NS" get pods -l gateway.networking.k8s.io/gateway-name=ingress \
    -o jsonpath='{.items[*].metadata.name}')" || return 1
  for pod in $pods; do
    kube get --raw "/api/v1/namespaces/$APP_NS/pods/$pod:9091/proxy/stats/prometheus" || return 1
  done | awk '/^envoy_http_downstream_rq_xx[{]envoy_response_code_class="5",envoy_http_conn_manager_prefix="https?_[0-9]+"[}] / { n += $2; seen = 1 }
    END { if (!seen) exit 1; print n }'
}

# sample SECONDS appends one sample to SOAK_FILE. A reading that fails is null.
sample() {
  local pods usage paid preflight errors
  pods="$(read_pods)" || pods=null
  usage="$(read_usage)" || usage=null
  # tiles.tripsPerMinute counts requested rides. A payment is captured only
  # for a completed one.
  paid="$(read_ops /evidence .scenarios.egress.capturesPerMinute)" || paid=null
  preflight="$(read_ops /preflight '{ok, failed: [.checks[] | select(.ok | not) | "\(.name): \(.detail)"]}')" || preflight=null
  errors="$(read_ingress_5xx)" || errors=null
  jq -nc --argjson t "$1" --argjson pods "$pods" --argjson usage "$usage" \
    --argjson paid "$paid" --argjson preflight "$preflight" --argjson errors "$errors" '{
      t: $t, at: (now | todate),
      pods: (if $pods == null then null else [$pods[] | . + ($usage // {})[.pod]] end),
      usage: ($usage != null), paidPerMinute: $paid, preflight: $preflight, ingress5xx: $errors
    }' >>"$SOAK_FILE"
  tail -n 1 "$SOAK_FILE" | jq -r 'def shown: if . == null then "not read" else tostring end;
    "minute \(.t / 60 | floor): pods \(.pods | if . == null then "not read" else length end)"
    + ", memory \(if .pods != null and .usage then "\([.pods[].memoryBytes | values] | add // 0 | . / 1048576 | round) MiB" else "not read" end)"
    + ", completed/min \(.paidPerMinute | shown)"
    + ", preflight \(.preflight | if . == null then "not read" elif .ok then "ok" else "FAILED (\(.failed | join("; ")))" end)"
    + ", ingress 5xx \(.ingress5xx | shown)"'
}

if ! command -v jq >/dev/null 2>&1; then
  echo "ERROR: the soak needs jq." >&2
  exit 1
fi

if [[ "${1:-}" == verdict ]]; then
  if [[ ! -r "${2:-}" ]]; then
    echo "usage: $0 [verdict FILE]" >&2
    exit 2
  fi
  verdict "$2"
  exit
fi

if [[ ! "$SOAK_MINUTES" =~ ^[1-9][0-9]*$ ]]; then
  echo "ERROR: SOAK_MINUTES must be a whole number of minutes, got \"$SOAK_MINUTES\"." >&2
  exit 1
fi
require_target
CONTEXT="$KUBE_CONTEXT"
tmp="${TMPDIR:-/tmp}"
SOAK_FILE="${SOAK_FILE:-${tmp%/}/hail-soak-$(date +%Y%m%d-%H%M%S).jsonl}"
if [[ -s "$SOAK_FILE" ]]; then
  echo "ERROR: $SOAK_FILE already has samples." >&2
  exit 1
fi

body="$(mktemp)"
trap 'rm -f "$body"' EXIT

# Chosen once, so that one run never mixes the two.
USAGE_SOURCE=kubelet
if kube get --raw /apis/metrics.k8s.io/v1beta1/pods >/dev/null 2>&1; then
  USAGE_SOURCE=metrics
fi
echo "Sampling for $SOAK_MINUTES min into $SOAK_FILE (memory from the $USAGE_SOURCE API)..."

start="$(date +%s)"
next="$start"
while :; do
  sample "$(($(date +%s) - start))"
  now="$(date +%s)"
  # Skips the slots a slow sample or a sleeping laptop missed.
  while ((next <= now)); do
    next=$((next + SAMPLE_EVERY))
  done
  if ((next > start + SOAK_MINUTES * 60)); then
    break
  fi
  sleep "$((next - now))"
done

echo
verdict "$SOAK_FILE"
