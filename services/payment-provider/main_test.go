package main

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/day0ops/hail/pkg/stub"
	"github.com/day0ops/hail/pkg/testutil"
)

func post(t *testing.T, h http.Handler, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/charges", strings.NewReader(body))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestCharge_SameKeySameRef(t *testing.T) {
	h := newProvider(0, func() float64 { return 1 }).handler()
	const body = `{"amountCents":1250,"currency":"USD"}`

	a := post(t, h, "trip-1", body)
	b := post(t, h, "trip-1", body)
	c := post(t, h, "trip-2", body)
	for _, rec := range []*httptest.ResponseRecorder{a, b, c} {
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
		}
	}
	if a.Body.String() != b.Body.String() {
		t.Errorf("same key gave different refs: %s vs %s", a.Body, b.Body)
	}
	if a.Body.String() == c.Body.String() {
		t.Errorf("different keys gave the same ref: %s", a.Body)
	}
	if !strings.Contains(a.Body.String(), `"providerRef":"ch_`) {
		t.Errorf("body = %s", a.Body)
	}
}

func TestCharge_BadRequests(t *testing.T) {
	h := newProvider(0, func() float64 { return 1 }).handler()
	tests := map[string]struct{ key, body string }{
		"missing key": {"", `{"amountCents":100,"currency":"USD"}`},
		"bad json":    {"k", `{`},
		"zero amount": {"k", `{"amountCents":0,"currency":"USD"}`},
		"negative":    {"k", `{"amountCents":-5,"currency":"USD"}`},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if rec := post(t, h, tc.key, tc.body); rec.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 (%s)", rec.Code, rec.Body)
			}
		})
	}
}

func TestCharge_FailRateRecordsNoState(t *testing.T) {
	roll := 0.0
	p := newProvider(0.5, func() float64 { return roll })
	h := p.handler()
	const body = `{"amountCents":100,"currency":"USD"}`

	if rec := post(t, h, "k", body); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if len(p.charges) != 0 {
		t.Fatalf("failed call recorded state: %v", p.charges)
	}
	roll = 0.9
	if rec := post(t, h, "k", body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestParseFailRate(t *testing.T) {
	for in, want := range map[string]float64{"": 0, "0": 0, "0.25": 0.25, "1": 1} {
		if got, err := parseFailRate(in); err != nil || got != want {
			t.Errorf("parseFailRate(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"x", "-0.1", "1.5", "NaN"} {
		if _, err := parseFailRate(in); err == nil {
			t.Errorf("parseFailRate(%q): expected error", in)
		}
	}
}

func TestCharge_ConcurrentSameKeyOneRef(t *testing.T) {
	h := newProvider(0, func() float64 { return 1 }).handler()
	const n = 50
	refs := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := post(t, h, "same", `{"amountCents":100,"currency":"USD"}`)
			refs[i] = rec.Body.String()
		}()
	}
	wg.Wait()
	for _, r := range refs {
		if r != refs[0] || !strings.Contains(r, "ch_") {
			t.Fatalf("refs differ: %q vs %q", r, refs[0])
		}
	}
}

func TestProviderServesTLSWhenConfigured(t *testing.T) {
	certFile, keyFile, pool := testutil.WriteSelfSignedCert(t)
	cfg := stub.Config{Port: "8080", TLS: &stub.TLS{Port: "8443", CertFile: certFile, KeyFile: keyFile}}
	plain, secure := stub.Servers(cfg, newProvider(0, func() float64 { return 1 }).handler())
	if secure == nil {
		t.Fatal("no TLS server with TLS configured")
	}
	plainURL := serve(t, plain, func(ln net.Listener) error { return plain.Serve(ln) })
	secureURL := serve(t, secure, func(ln net.Listener) error { return secure.ServeTLS(ln, certFile, keyFile) })

	tlsClient := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req := newRequest(t, http.MethodPost, "https://"+secureURL+"/charges", `{"amountCents":100,"currency":"USD"}`)
	req.Header.Set("Idempotency-Key", "k")
	resp, err := tlsClient.Do(req)
	if err != nil {
		t.Fatalf("TLS charge: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("TLS charge status = %d, want 200", resp.StatusCode)
	}

	// The API is TLS-only; plain HTTP is left to the kubelet's probes.
	plainCases := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/readyz", http.StatusOK},
		{http.MethodPost, "/charges", http.StatusNotFound},
	}
	for _, tc := range plainCases {
		req := newRequest(t, tc.method, "http://"+plainURL+tc.path, `{}`)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("plain %s: %v", tc.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("plain %s status = %d, want %d", tc.path, resp.StatusCode, tc.want)
		}
	}
}

func TestProviderServesPlainWithoutTLS(t *testing.T) {
	plain, secure := stub.Servers(stub.Config{Port: "8080"}, newProvider(0, func() float64 { return 1 }).handler())
	if secure != nil {
		t.Fatal("TLS server built without TLS configured")
	}
	addr := serve(t, plain, func(ln net.Listener) error { return plain.Serve(ln) })
	req := newRequest(t, http.MethodPost, "http://"+addr+"/charges", `{"amountCents":100,"currency":"USD"}`)
	req.Header.Set("Idempotency-Key", "k")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("plain charge: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("plain charge status = %d, want 200", resp.StatusCode)
	}
}

// serve runs srv on a loopback listener until the test ends and returns its
// host:port.
func serve(t *testing.T, srv *http.Server, run func(net.Listener) error) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = run(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

// newRequest builds a client request for url with body, failing the test if
// it can't.
func newRequest(t *testing.T, method, url, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	return req
}
