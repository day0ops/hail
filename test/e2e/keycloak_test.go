//go:build e2e

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	keycloakRealm = "hail"
	// simRiderPassword and fixturePassword must match
	// deploy/chart/values.yaml's keycloak.testPasswords.{simRider,fixture}:
	// Helm values, not readable from Go, so these are deliberate duplicates,
	// not a bug.
	simRiderPassword = "hail-sim-rider-test-pw"
	fixturePassword  = "hail-fixture-test-pw"
	// expectedIssuer is keycloak.publicURL + keycloak.relativePath (the
	// chart's KC_HOSTNAME) + the realm path.
	expectedIssuer = "http://localhost:8080/auth/realms/hail"
)

// keycloakToken runs a direct grant for username against the public
// hail-sim client, through Keycloak port-forwarded at port, and returns the
// access token.
func keycloakToken(t *testing.T, port int, username, password string) string {
	t.Helper()
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {"hail-sim"},
		"username":   {username},
		"password":   {password},
	}
	tokenURL := fmt.Sprintf("http://127.0.0.1:%d/auth/realms/%s/protocol/openid-connect/token", port, keycloakRealm)
	resp, err := httpClient.PostForm(tokenURL, form)
	if err != nil {
		t.Fatalf("direct grant for %s: %v", username, err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		ErrorDesc   string `json:"error_description"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("direct grant for %s: decode response: %v", username, err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("direct grant for %s: status %d: %s: %s", username, resp.StatusCode, body.Error, body.ErrorDesc)
	}
	if body.AccessToken == "" {
		t.Fatalf("direct grant for %s: 200 response had no access_token", username)
	}
	return body.AccessToken
}

// tokenClaims is the subset of a JWT's payload this suite asserts on. Tier
// and Roles only decode correctly if the realm's protocol mappers emit them
// as top-level claims (spec 9): a nested realm_access.roles claim would
// leave Roles empty here.
type tokenClaims struct {
	Issuer string   `json:"iss"`
	Tier   string   `json:"tier"`
	Roles  []string `json:"roles"`
	// Audience is a string or an array in a JWT; see audiences.
	Audience json.RawMessage `json:"aud"`
}

// audiences normalizes the aud claim, which Keycloak emits as a bare string
// for a single audience and an array otherwise.
func (c tokenClaims) audiences() []string {
	var many []string
	if json.Unmarshal(c.Audience, &many) == nil {
		return many
	}
	var one string
	if json.Unmarshal(c.Audience, &one) == nil {
		return []string{one}
	}
	return nil
}

// decodeClaims decodes a JWT's payload (no signature check -- the test only
// reads claims, it doesn't need to verify the token).
func decodeClaims(t *testing.T, token string) tokenClaims {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d dot-separated parts, want 3: %s", len(parts), token)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode token payload: %v", err)
	}
	var claims tokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal token payload: %v", err)
	}
	return claims
}

// keycloakPodReplacedTimeout bounds how long the restart assertion waits
// for a new Keycloak pod to appear and become Ready: production-mode
// Keycloak recomputes its build-time options on every start, which takes
// noticeably longer than a dev-mode boot.
const keycloakPodReplacedTimeout = 3 * time.Minute

// TestKeycloakRealmImport asserts the realm import's seeded sim-rider-01
// user can sign in through hail-sim with the issuer pinned by KC_HOSTNAME,
// and that both still hold after a Keycloak pod replacement -- proving the
// pinned signing key (and the realm's imported data generally) survives a
// restart instead of being dropped or regenerated against the fresh pod.
func TestKeycloakRealmImport(t *testing.T) {
	const rider = "sim-rider-01"

	port := portForward(t, "rideshare-infra", "keycloak", 8080)
	token := keycloakToken(t, port, rider, simRiderPassword)
	if iss := decodeClaims(t, token).Issuer; iss != expectedIssuer {
		t.Fatalf("token issuer = %q, want %q", iss, expectedIssuer)
	}

	oldPod := kubectl(t, "-n", "rideshare-infra", "get", "pod", "-l", "app=keycloak", "-o", "name")
	if oldPod == "" {
		t.Fatalf("no keycloak pod found before restart")
	}
	kubectl(t, "-n", "rideshare-infra", "delete", "pod", "-l", "app=keycloak")

	eventually(t, "keycloak pod replaced and Ready", keycloakPodReplacedTimeout, func() (bool, error) {
		name := kubectl(t, "-n", "rideshare-infra", "get", "pod", "-l", "app=keycloak", "-o", "name")
		if name == "" || name == oldPod {
			return false, fmt.Errorf("no replacement pod yet (have %q)", name)
		}
		ready := kubectl(t, "-n", "rideshare-infra", "get", "pod", "-l", "app=keycloak",
			"-o", "jsonpath={.items[0].status.conditions[?(@.type=='Ready')].status}")
		if ready != "True" {
			return false, fmt.Errorf("replacement pod %s not Ready yet (ready=%q)", name, ready)
		}
		return true, nil
	})

	// The original port-forward tunnels to the deleted pod's IP and is now
	// dead; open a fresh one, which resolves the Service to the new pod.
	port2 := portForward(t, "rideshare-infra", "keycloak", 8080)
	token2 := keycloakToken(t, port2, rider, simRiderPassword)
	if iss := decodeClaims(t, token2).Issuer; iss != expectedIssuer {
		t.Fatalf("token issuer after restart = %q, want %q", iss, expectedIssuer)
	}
}

// TestKeycloakRealmFlatClaims asserts the realm import's protocol mappers
// emit "tier" and "roles" as top-level token claims, not nested under
// realm_access.roles -- kgateway's JWT claim-to-header mapping (a later
// task) depends on reading them as flat fields.
func TestKeycloakRealmFlatClaims(t *testing.T) {
	port := portForward(t, "rideshare-infra", "keycloak", 8080)

	// sim-rider-03 is beta per rider-simulator's betaEvery=3 rule
	// (services/rider-simulator/internal/riders/riders.go).
	betaToken := keycloakToken(t, port, "sim-rider-03", simRiderPassword)
	if tier := decodeClaims(t, betaToken).Tier; tier != "beta" {
		t.Fatalf("sim-rider-03 token tier claim = %q, want %q", tier, "beta")
	}

	if aud := decodeClaims(t, betaToken).audiences(); !slices.Contains(aud, "hail-api") {
		t.Fatalf("sim-rider-03 token aud claim = %v, want it to contain %q", aud, "hail-api")
	}

	opsToken := keycloakToken(t, port, "ops", fixturePassword)
	if roles := decodeClaims(t, opsToken).Roles; !slices.Contains(roles, "ops") {
		t.Fatalf("ops token roles claim = %v, want it to contain %q", roles, "ops")
	}
}
