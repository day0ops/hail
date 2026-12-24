//go:build e2e

package e2e

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// hiddenPaths are ways to the Keycloak admin console and the master realm. All
// must answer 404. The last two only stay hidden if the gateway normalises
// the path before it matches routes.
var hiddenPaths = []string{
	"/auth",
	"/auth/admin/master/console/",
	"/auth/realms/hailx",
	"/auth/realms/master/.well-known/openid-configuration",
	"/auth//admin/master/console/",
	"/auth/realms/hail/../master/.well-known/openid-configuration",
	"/auth/realms/hail/%2e%2e/master/.well-known/openid-configuration",
}

// refusedPaths are odder spellings that Keycloak or the gateway may refuse
// with another 4xx.
var refusedPaths = []string{
	"/auth/realms/hail/..%2f..%2fadmin/master/console/",
	"/auth/realms/hail/..;/master/.well-known/openid-configuration",
}

// getRaw sends a GET for path, byte for byte, and returns the status without
// following redirects. An Opaque URL goes into the request line as it is; see
// TestRawPathIsSentUnchanged.
func getRaw(t *testing.T, baseURL, path string) int {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", baseURL, err)
	}
	u.Opaque = path
	client := *httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(&http.Request{Method: http.MethodGet, URL: u})
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestRawPathIsSentUnchanged proves on the wire that getRaw leaves dot
// segments, doubled slashes and escapes alone, over HTTP/1.1 and HTTP/2.
// Without that, TestKeycloakAdminHidden would only test Go's URL cleaning.
func TestRawPathIsSentUnchanged(t *testing.T) {
	for _, proto := range []string{"HTTP/1.1", "HTTP/2.0"} {
		t.Run(proto, func(t *testing.T) {
			var got, gotProto string
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got, gotProto = r.RequestURI, r.Proto
			}))
			if proto == "HTTP/2.0" {
				server.EnableHTTP2 = true
				server.StartTLS()
				defer func(c *http.Client) { httpClient = c }(httpClient)
				httpClient = server.Client()
			} else {
				server.Start()
			}
			defer server.Close()
			for _, path := range append(hiddenPaths, refusedPaths...) {
				getRaw(t, server.URL, path)
				if got != path || gotProto != proto {
					t.Errorf("server got %q over %s, want %q over %s", got, gotProto, path, proto)
				}
			}
		})
	}
}

// TestKeycloakAdminHidden checks the public address does not lead to the
// Keycloak admin console or the master realm, on an install that hides them.
func TestKeycloakAdminHidden(t *testing.T) {
	// The routes decide this, so ask them: hidden, web answers 404; exposed,
	// Keycloak answers with the console or a redirect to it.
	switch status := getRaw(t, gatewayURL, "/auth/admin/"); {
	case status == http.StatusNotFound:
	case status/100 == 2 || status/100 == 3:
		t.Skipf("GET /auth/admin/ answered %d, so this install exposes the Keycloak admin console (keycloak.exposeAdmin=true). Only the laptop should", status)
	default:
		t.Fatalf("GET /auth/admin/: status %d, want 404 or an exposed console", status)
	}
	// A 404 below means nothing unless Keycloak is reachable.
	if status := getRaw(t, gatewayURL, "/auth/realms/hail/.well-known/openid-configuration"); status != http.StatusOK {
		t.Fatalf("the hail realm: status %d, want 200", status)
	}
	for _, path := range hiddenPaths {
		if status := getRaw(t, gatewayURL, path); status != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, status)
		}
	}
	for _, path := range refusedPaths {
		if status := getRaw(t, gatewayURL, path); status/100 != 4 {
			t.Errorf("GET %s: status %d, want 4xx", path, status)
		}
	}
}
