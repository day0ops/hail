#!/usr/bin/env bash
# Asserts item 10 of the spike gate: a guest user created on demand through
# Keycloak's Admin API (the shape the real `join` service will use) can
# immediately sign in through direct grant. Applies
# hack/spike/manifests/keycloak.yaml (pinned Keycloak, dev-file/H2 storage,
# realm "spike" imported at startup), asserts, then deletes everything it
# created on exit so the checks stay independent. Takes no arguments. Prints
# one PASS/FAIL line per assertion and exits non-zero if any assertion
# fails.
#
# Note: this script deliberately avoids a bash variable named USERNAME --
# some shells re-expand it to the host login name even after a local
# assignment, which silently renames the test user.
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
# shellcheck source=hack/spike/lib.sh
source "$SCRIPT_DIR/lib.sh"
# shellcheck disable=SC1091
source "$REPO_ROOT/deploy/platform/versions.env"

KCTX=(--context "$KUBECTL_CONTEXT")
WORKDIR="$(mktemp -d)"
SUBSTITUTED_MANIFEST="$WORKDIR/keycloak.yaml"
KC_URL="http://keycloak.spike-identity.svc.cluster.local:8080"
CURL_MAX_TIME=5

GUEST_USER="guest-$(date +%s)"
GUEST_PASSWORD="spike-guest-test-password"
GUEST_FIRST="Guest"
GUEST_LAST="7F3A"
GUEST_EMAIL="${GUEST_USER}@example.invalid"

cleanup() {
  if ! kubectl "${KCTX[@]}" delete -f "$SUBSTITUTED_MANIFEST" --ignore-not-found >/dev/null 2>&1; then
    echo "warning: cleanup failed to delete $SUBSTITUTED_MANIFEST" >&2
  fi
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

# -------------------- wait out any leftover run --------------------
kubectl "${KCTX[@]}" delete namespace spike-identity --ignore-not-found >/dev/null 2>&1
namespace_gone() {
  ! kubectl "${KCTX[@]}" get namespace spike-identity -o name 2>/dev/null | grep -q .
}
if ! wait_for 30 namespace_gone; then
  fail "spike-identity namespace from an earlier run was still present after 30s"
  exit "$SPIKE_FAILED"
fi

# -------------------- apply the manifest --------------------
sed "s#KEYCLOAK_IMAGE_PLACEHOLDER#quay.io/keycloak/keycloak:${KEYCLOAK_VERSION}#" \
  "$SCRIPT_DIR/manifests/keycloak.yaml" > "$SUBSTITUTED_MANIFEST"

apply_out=$(kubectl "${KCTX[@]}" apply -f "$SUBSTITUTED_MANIFEST" 2>&1) || {
  echo "error: kubectl apply -f $SUBSTITUTED_MANIFEST failed:" >&2
  echo "$apply_out" >&2
  exit 1
}
kubectl "${KCTX[@]}" -n spike-identity rollout status deploy/keycloak --timeout=180s >/dev/null

# -------------------- helpers --------------------
# kc_curl <method> <url> <curl-args...>
# Issues one admin/token-endpoint call from inside the mesh (Keycloak has no
# NodePort), via the spike-app curl client. Sets $status/$body.
kc_curl() {
  local method="$1" url="$2"; shift 2
  local out
  out=$(in_client spike-app curl -s -o - -w '\n%{http_code}' -X "$method" --max-time "$CURL_MAX_TIME" "$url" "$@" 2>/dev/null)
  status="${out##*$'\n'}"
  body="${out%$'\n'"$status"}"
}

json_get() {
  # json_get <jq-ish python expression on "d">
  python3 -I -c "
import json, sys
d = json.loads(sys.stdin.read())
print($1)
"
}

# -------------------- get an admin token from spike-admin's service account --------------------
admin_token=""
admin_token_ready() {
  kc_curl POST "$KC_URL/realms/spike/protocol/openid-connect/token" \
    -d grant_type=client_credentials -d client_id=spike-admin -d client_secret=spike-admin-test-secret
  [[ "$status" == "200" ]] || return 1
  admin_token=$(json_get 'd["access_token"]' <<<"$body" 2>/dev/null)
  [[ -n "$admin_token" ]]
}
if ! wait_for 30 admin_token_ready; then
  fail "client-credentials token request for spike-admin (realm-management manage-users) never returned 200 with an access_token"
  exit "$SPIKE_FAILED"
fi
pass "spike-admin client-credentials grant returned an access token (status $status)"

# -------------------- create the guest user through the Admin API --------------------
create_body=$(cat <<EOF
{
  "username": "${GUEST_USER}",
  "enabled": true,
  "firstName": "${GUEST_FIRST}",
  "lastName": "${GUEST_LAST}",
  "email": "${GUEST_EMAIL}",
  "emailVerified": true,
  "requiredActions": [],
  "attributes": {"guest": ["true"]}
}
EOF
)
kc_curl POST "$KC_URL/admin/realms/spike/users" \
  -H "Authorization: Bearer $admin_token" -H "Content-Type: application/json" -d "$create_body"
if [[ "$status" == "201" ]]; then
  pass "POST /admin/realms/spike/users created $GUEST_USER (status 201)"
else
  fail "POST /admin/realms/spike/users returned $status (want 201), body=[$body]"
  exit "$SPIKE_FAILED"
fi

kc_curl GET "$KC_URL/admin/realms/spike/users?username=${GUEST_USER}" -H "Authorization: Bearer $admin_token"
guest_id=$(json_get 'd[0]["id"]' <<<"$body" 2>/dev/null)
if [[ -z "$guest_id" ]]; then
  fail "GET /admin/realms/spike/users?username=${GUEST_USER} did not return the created user; can't continue"
  exit "$SPIKE_FAILED"
fi

# -------------------- attributes round-trip --------------------
round_trip_ok=$(python3 -I -c "
import json, sys
d = json.loads(sys.stdin.read())[0]
ok = (
    d.get('firstName') == '${GUEST_FIRST}'
    and d.get('lastName') == '${GUEST_LAST}'
    and d.get('email') == '${GUEST_EMAIL}'
    and d.get('attributes', {}).get('guest') == ['true']
)
print('1' if ok else '0')
" <<<"$body" 2>/dev/null)
if [[ "$round_trip_ok" == "1" ]]; then
  pass "created user's firstName/lastName/email/guest=true attributes round-trip through GET /admin/realms/spike/users/$guest_id"
else
  fail "created user's attributes did not round-trip: $body"
fi

# -------------------- set a non-temporary password --------------------
kc_curl PUT "$KC_URL/admin/realms/spike/users/$guest_id/reset-password" \
  -H "Authorization: Bearer $admin_token" -H "Content-Type: application/json" \
  -d "{\"type\":\"password\",\"value\":\"${GUEST_PASSWORD}\",\"temporary\":false}"
if [[ "$status" == "204" ]]; then
  pass "PUT /admin/realms/spike/users/$guest_id/reset-password set a non-temporary password (status 204)"
else
  fail "PUT .../reset-password returned $status (want 204), body=[$body]"
  exit "$SPIKE_FAILED"
fi

# -------------------- direct grant signs the guest straight in --------------------
kc_curl POST "$KC_URL/realms/spike/protocol/openid-connect/token" \
  -d grant_type=password -d client_id=spike-direct-grant -d client_secret=spike-direct-grant-test-secret \
  -d "username=${GUEST_USER}" -d "password=${GUEST_PASSWORD}"
if [[ "$status" == "200" ]]; then
  pass "direct grant (spike-direct-grant) for $GUEST_USER returned 200"
else
  fail "direct grant for $GUEST_USER returned $status (want 200), body=[$body]"
  exit "$SPIKE_FAILED"
fi

access_token=$(json_get 'd["access_token"]' <<<"$body" 2>/dev/null)
token_sub=$(python3 -I -c "
import base64, json, sys
token = sys.argv[1]
payload_b64 = token.split('.')[1]
payload_b64 += '=' * (-len(payload_b64) % 4)
payload = json.loads(base64.urlsafe_b64decode(payload_b64))
print(payload.get('sub', ''))
" "$access_token" 2>/dev/null)

if [[ "$token_sub" == "$guest_id" ]]; then
  pass "direct grant token's sub ($token_sub) equals the Admin-API-created user id"
else
  fail "direct grant token's sub ($token_sub) does not equal the created user id ($guest_id)"
fi

exit "$SPIKE_FAILED"
