package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<html>app</html>")},
		"assets/app-abc123.js": {Data: []byte("console.log(1)")},
		"favicon.svg":          {Data: []byte("<svg/>")},
	}
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestSPAFallback(t *testing.T) {
	h := newHandler(testFS(), config{})

	for _, path := range []string{"/", "/ride", "/callback", "/trips/42"} {
		rec := get(t, h, path)
		if rec.Code != http.StatusOK || rec.Body.String() != "<html>app</html>" {
			t.Errorf("GET %s = %d %q, want index.html", path, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s Cache-Control = %q, want no-cache", path, got)
		}
	}

	for _, path := range []string{"/missing.js", "/assets/missing-abc.js", "/favicon.png"} {
		if rec := get(t, h, path); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestAssetCacheHeaders(t *testing.T) {
	h := newHandler(testFS(), config{})

	rec := get(t, h, "/assets/app-abc123.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("asset status = %d", rec.Code)
	}
	if got, want := rec.Header().Get("Cache-Control"), "public, max-age=31536000, immutable"; got != want {
		t.Errorf("asset Cache-Control = %q, want %q", got, want)
	}

	if got := get(t, h, "/favicon.svg").Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("unhashed file Cache-Control = %q, want no-cache", got)
	}
	if got := get(t, h, "/index.html").Header().Get("Cache-Control"); got != "no-cache" {
		t.Errorf("index.html Cache-Control = %q, want no-cache", got)
	}
}

func TestConfigJSONFromEnv(t *testing.T) {
	t.Setenv("PUBLIC_URL", "http://localhost:8080/")
	t.Setenv("OIDC_CLIENT_ID", "hail-web")
	cfg, err := configFromEnv()
	if err != nil {
		t.Fatal(err)
	}

	rec := get(t, newHandler(testFS(), cfg), "/config.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"publicURL": "http://localhost:8080",
		"authority": "http://localhost:8080/auth/realms/hail",
		"clientId":  "hail-web",
	}
	if len(body) != len(want) {
		t.Errorf("body = %v, want %v", body, want)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("body[%q] = %q, want %q", k, body[k], v)
		}
	}
}

func TestConfigFromEnvRequiresPublicURL(t *testing.T) {
	t.Setenv("PUBLIC_URL", "")
	t.Setenv("OIDC_CLIENT_ID", "hail-web")
	if _, err := configFromEnv(); err == nil {
		t.Error("want error for empty PUBLIC_URL")
	}
}

func TestNoDirectoryListing(t *testing.T) {
	h := newHandler(testFS(), config{})

	for _, path := range []string{"/assets", "/assets/"} {
		rec := get(t, h, path)
		if rec.Code == http.StatusOK && rec.Body.String() != "<html>app</html>" {
			t.Errorf("GET %s leaked %q", path, rec.Body.String())
		}
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d", path, rec.Code)
		}
	}
}

func TestRejectsNonGET(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler(testFS(), config{}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/ride", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", rec.Code)
	}
}

func TestBackendPrefixesAre404JSON(t *testing.T) {
	h := newHandler(testFS(), config{})

	for _, path := range []string{"/api", "/api/unknown", "/auth/x", "/tiles/1/2/3"} {
		rec := get(t, h, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("GET %s Content-Type = %q, want application/json", path, got)
		}
	}

	if rec := get(t, h, "/apiary"); rec.Code != http.StatusOK {
		t.Errorf("GET /apiary = %d, want SPA fallback", rec.Code)
	}
}

// TestSecurityHeaders checks the baseline headers on every kind of response:
// the SPA shell, a hashed asset, the runtime config, a backend-prefix 404 and
// a method error.
func TestSecurityHeaders(t *testing.T) {
	h := newHandler(testFS(), config{})
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
		"Content-Security-Policy": "frame-ancestors 'none'",
		"X-Frame-Options":         "DENY",
	}

	recs := map[string]*httptest.ResponseRecorder{}
	for _, path := range []string{"/ride", "/assets/app-abc123.js", "/config.json", "/api/nope", "/missing.js"} {
		recs["GET "+path] = get(t, h, path)
	}
	post := httptest.NewRecorder()
	h.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/ride", nil))
	recs["POST /ride"] = post

	for req, rec := range recs {
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("%s %s = %q, want %q", req, k, got, v)
			}
		}
	}
}
