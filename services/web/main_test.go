package main

import (
	"crypto/sha256"
	"encoding/base64"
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
		"Content-Security-Policy": policy("'self'"),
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

// policy is the full content security policy with scriptSrc as its script sources.
func policy(scriptSrc string) string {
	return "default-src 'none'; script-src " + scriptSrc + "; worker-src 'self'; style-src 'self'; " +
		"img-src 'self' data: blob:; font-src 'self'; connect-src 'self'; manifest-src 'self'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

func hashSource(script string) string {
	sum := sha256.Sum256([]byte(script))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func TestContentSecurityPolicy(t *testing.T) {
	const script = "\n      if (a && b < 2) { t = \"<p>&amp;</p>\"; }\n    "
	page := func(inline string) []byte {
		return []byte("<!doctype html><html><head><!-- <script>no()</script> --><script>" + inline +
			`</script><script type="module" crossorigin src="/assets/index.js"></script></head></html>`)
	}

	if got, want := contentSecurityPolicy(page(script)), policy("'self' "+hashSource(script)); got != want {
		t.Errorf("one inline script:\n got %s\nwant %s", got, want)
	}
	if contentSecurityPolicy(page(script)) == contentSecurityPolicy(page(script+";")) {
		t.Error("changing the script kept the same policy")
	}
	two := []byte("<script>a()</script><body><script>b()</script>")
	if got, want := contentSecurityPolicy(two), policy("'self' "+hashSource("a()")+" "+hashSource("b()")); got != want {
		t.Errorf("two inline scripts:\n got %s\nwant %s", got, want)
	}
	for name, index := range map[string][]byte{"no inline script": []byte(`<script src="/a.js"></script>`), "no page": nil} {
		if got, want := contentSecurityPolicy(index), policy("'self'"); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}

func TestPolicyComesFromIndexHTML(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<script>a()</script>")}}
	rec := get(t, newHandler(fsys, config{}), "/ride")
	if got, want := rec.Header().Get("Content-Security-Policy"), policy("'self' "+hashSource("a()")); got != want {
		t.Errorf("policy:\n got %s\nwant %s", got, want)
	}

	// A build without the bundle still serves.
	rec = get(t, newHandler(fstest.MapFS{}, config{}), "/config.json")
	if got, want := rec.Header().Get("Content-Security-Policy"), policy("'self'"); rec.Code != http.StatusOK || got != want {
		t.Errorf("without index.html = %d %s", rec.Code, got)
	}
}

func TestStrictTransportSecurity(t *testing.T) {
	for publicURL, want := range map[string]string{
		"https://hail.example.com": "max-age=31536000",
		"http://localhost:8080":    "",
	} {
		rec := get(t, newHandler(testFS(), config{PublicURL: publicURL}), "/ride")
		if got := rec.Header().Get("Strict-Transport-Security"); got != want {
			t.Errorf("PUBLIC_URL %s: Strict-Transport-Security = %q, want %q", publicURL, got, want)
		}
	}
}
