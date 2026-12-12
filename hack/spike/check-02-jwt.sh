#!/usr/bin/env bash
# Asserts item 2 of the spike gate: kgateway enforces JWT on ingress into
# spike-app -- no token is rejected, a valid token's claims land in trusted
# x-rider-* headers that a client-forged header can't override, and a role
# check on /ops only lets tokens with the "ops" role through. Idempotent and
# read-only (mints its own tokens via bin/jwtgen, makes no cluster changes).
# Takes no arguments. Prints one PASS/FAIL line per assertion and exits
# non-zero if any assertion fails.
#
# Every denial assertion checks the response body for the enforcing proxy's
# own error text (Envoy/kgateway's jwt_authn and RBAC filters), so a 401/403
# from a missing route can't pass as a denial.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"

JWTGEN="$REPO_ROOT/bin/jwtgen"
BASE_URL="http://localhost:8080"

if [[ ! -x "$JWTGEN" ]]; then
  echo "error: $JWTGEN not found or not executable; run hack/spike/images.sh (or make spike-workloads) first" >&2
  exit 1
fi

# request <path> [curl-args...]
# Issues a request, setting the globals $status and $body. No subshell, so
# both survive for callers that poll it with wait_for.
request() {
  local path="$1"; shift
  local out
  out=$(curl -s -o - -w '\n%{http_code}' "$BASE_URL$path" "$@")
  status="${out##*$'\n'}"
  body="${out%$'\n'"$status"}"
}

# poll_request <path> <want-status> [curl-args...]
# Re-issues the request until $status matches want_status or 30s elapse
# (route/policy propagation can lag just after an apply). Leaves $status and
# $body from the last attempt for the caller to assert on.
poll_request() {
  local path="$1"; shift
  local want_status="$1"; shift
  local -a extra_args=("$@")
  check_status() {
    request "$path" "${extra_args[@]}"
    [[ "$status" == "$want_status" ]]
  }
  wait_for 30 check_status
}

# -------------------- no token --------------------
poll_request /echo 401
if [[ "$status" == "401" ]] && grep -qi "Jwt is missing" <<<"$body"; then
  pass "GET /echo with no token returns 401 (Jwt is missing)"
else
  fail "GET /echo with no token returned $status, body: $(head -c 200 <<<"$body")"
fi

# -------------------- valid token --------------------
rider_token=$("$JWTGEN" -sub rider-1 -tier beta)
poll_request /echo 200 -H "Authorization: Bearer $rider_token"
if [[ "$status" == "200" ]] \
  && grep -qi '"x-rider-id": "rider-1"' <<<"$body" \
  && grep -qi '"x-rider-tier": "beta"' <<<"$body"; then
  pass "GET /echo with a valid token returns 200 with x-rider-id/x-rider-tier echoed"
else
  fail "GET /echo with a valid token returned $status, body: $(head -c 300 <<<"$body")"
fi

# -------------------- forged client header is overridden --------------------
poll_request /echo 200 -H "Authorization: Bearer $rider_token" -H "x-rider-id: forged"
if [[ "$status" == "200" ]] && grep -qi '"x-rider-id": "rider-1"' <<<"$body" && ! grep -qi '"x-rider-id": "forged"' <<<"$body"; then
  pass "GET /echo with a forged x-rider-id header still echoes x-rider-id: rider-1 from the token"
else
  fail "GET /echo with a forged x-rider-id header did not get the trusted claim value, body: $(head -c 300 <<<"$body")"
fi

# -------------------- /ops without the ops role --------------------
poll_request /ops 403 -H "Authorization: Bearer $rider_token"
if [[ "$status" == "403" ]] && grep -qi "RBAC: access denied" <<<"$body"; then
  pass "GET /ops with a token lacking the ops role returns 403 (RBAC: access denied)"
else
  fail "GET /ops with a token lacking the ops role returned $status, body: $(head -c 200 <<<"$body")"
fi

# -------------------- /ops with the ops role --------------------
ops_token=$("$JWTGEN" -sub ops-1 -tier beta -roles ops)
poll_request /ops 200 -H "Authorization: Bearer $ops_token"
if [[ "$status" == "200" ]]; then
  pass "GET /ops with a token carrying the ops role returns 200"
else
  fail "GET /ops with a token carrying the ops role returned $status, body: $(head -c 200 <<<"$body")"
fi

# -------------------- expired token --------------------
expired_token=$("$JWTGEN" -sub rider-1 -tier beta -exp -1h)
poll_request /echo 401 -H "Authorization: Bearer $expired_token"
if [[ "$status" == "401" ]] && grep -qi "Jwt verification fails\|Jwt is expired" <<<"$body"; then
  pass "GET /echo with an expired token returns 401 (Jwt verification fails)"
else
  fail "GET /echo with an expired token returned $status, body: $(head -c 200 <<<"$body")"
fi

exit "$SPIKE_FAILED"
