package riders

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeKeycloak struct {
	srv      *httptest.Server
	calls    atomic.Int32
	status   atomic.Int32
	lifetime atomic.Int32
	mu       sync.Mutex
	last     map[string]string
}

func newFakeKeycloak(t *testing.T, lifetime int) *fakeKeycloak {
	t.Helper()
	f := &fakeKeycloak{}
	f.status.Store(http.StatusOK)
	f.lifetime.Store(int32(lifetime))
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := f.calls.Add(1)
		_ = r.ParseForm()
		f.mu.Lock()
		f.last = map[string]string{}
		for k := range r.PostForm {
			f.last[k] = r.PostForm.Get(k)
		}
		f.mu.Unlock()
		if st := int(f.status.Load()); st != http.StatusOK {
			http.Error(w, "nope", st)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": fmt.Sprintf("tok-%s-%d", r.PostForm.Get("username"), n),
			"expires_in":   f.lifetime.Load(),
		})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newGatewayIdentity(f *fakeKeycloak, now func() time.Time) *GatewayIdentity {
	return &GatewayIdentity{TokenURL: f.srv.URL, ClientID: "hail-sim", Password: "pw", Now: now}
}

func apply(t *testing.T, g *GatewayIdentity, idx int) *http.Request {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
	if err := g.Apply(req, idx); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return req
}

func TestGatewayIdentityCachesToken(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	g := newGatewayIdentity(f, nil)
	a := apply(t, g, 0).Header.Get("Authorization")
	b := apply(t, g, 0).Header.Get("Authorization")
	if a != b {
		t.Errorf("token changed within lifetime: %q vs %q", a, b)
	}
	if got := f.calls.Load(); got != 1 {
		t.Errorf("token endpoint calls = %d, want 1", got)
	}
	apply(t, g, 1)
	if got := f.calls.Load(); got != 2 {
		t.Errorf("calls after second rider = %d, want 2", got)
	}
}

func TestGatewayIdentityRefreshesNearExpiry(t *testing.T) {
	f := newFakeKeycloak(t, 100)
	now := time.Unix(1000, 0)
	g := newGatewayIdentity(f, func() time.Time { return now })
	apply(t, g, 0)
	now = now.Add(60 * time.Second)
	apply(t, g, 0)
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("calls before skew window = %d, want 1", got)
	}
	now = now.Add(15 * time.Second) // 75s elapsed, 25s left: inside the skew
	apply(t, g, 0)
	if got := f.calls.Load(); got != 2 {
		t.Errorf("calls inside skew window = %d, want 2", got)
	}
}

func TestGatewayIdentitySetsBearerNotRiderHeaders(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	g := newGatewayIdentity(f, nil)
	req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
	if err := g.Apply(req, 2); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer tok-sim-rider-03-") {
		t.Errorf("Authorization = %q", got)
	}
	if req.Header.Get("x-rider-id") != "" || req.Header.Get("x-rider-tier") != "" {
		t.Errorf("rider headers set: %v", req.Header)
	}
	want := map[string]string{"grant_type": "password", "client_id": "hail-sim", "username": "sim-rider-03", "password": "pw"}
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range want {
		if f.last[k] != v {
			t.Errorf("form %s = %q, want %q", k, f.last[k], v)
		}
	}
}

func TestGatewayIdentityTokenFailureSurfaces(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	f.status.Store(http.StatusUnauthorized)
	g := newGatewayIdentity(f, nil)
	req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
	if err := g.Apply(req, 0); err == nil {
		t.Fatal("Apply succeeded, want error")
	}
	if req.Header.Get("Authorization") != "" {
		t.Error("Authorization set despite failure")
	}
}

func TestGatewayIdentityInvalidateRefetches(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	g := newGatewayIdentity(f, nil)
	apply(t, g, 0)
	g.Invalidate(0, apply(t, g, 0).Header.Get("Authorization"))
	apply(t, g, 0)
	if got := f.calls.Load(); got != 2 {
		t.Errorf("calls = %d, want 2", got)
	}
}

func TestGatewayIdentityConcurrentSameRiderFetchesOnce(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	g := newGatewayIdentity(f, nil)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
			_ = g.Apply(req, 0)
		}()
	}
	wg.Wait()
	if got := f.calls.Load(); got != 1 {
		t.Errorf("calls = %d, want 1", got)
	}
}

func TestParseAuthMode(t *testing.T) {
	for _, in := range []string{"", "direct", "gateway"} {
		if _, err := ParseAuthMode(in); err != nil {
			t.Errorf("ParseAuthMode(%q): %v", in, err)
		}
	}
	if _, err := ParseAuthMode("bogus"); err == nil {
		t.Error("ParseAuthMode(bogus) succeeded, want error")
	}
}

type failingIdentity struct{}

func (failingIdentity) Apply(*http.Request, int) error { return http.ErrNoCookie }

func TestApplyErrorFailsTheAttempt(t *testing.T) {
	var hit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	t.Cleanup(srv.Close)
	s, err := New(Config{TripURL: srv.URL, QueryURL: srv.URL, Identity: failingIdentity{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.do(t.Context(), 0, http.MethodGet, srv.URL, nil, ""); err == nil {
		t.Fatal("do succeeded, want error")
	}
	if hit.Load() {
		t.Error("request sent despite identity failure")
	}
}

func TestUnauthorizedDropsCachedToken(t *testing.T) {
	f := newFakeKeycloak(t, 3600)
	g := newGatewayIdentity(f, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	t.Cleanup(srv.Close)
	s, err := New(Config{TripURL: srv.URL, QueryURL: srv.URL, Identity: g})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, _, err := s.do(t.Context(), 0, http.MethodGet, srv.URL, nil, ""); err != nil || status != http.StatusUnauthorized {
			t.Fatalf("do = %d, %v", status, err)
		}
	}
	if got := f.calls.Load(); got != 2 {
		t.Errorf("token calls = %d, want 2 (refetch after 401)", got)
	}
}

func TestGatewayIdentityStaleInvalidateKeepsFresherToken(t *testing.T) {
	f := newFakeKeycloak(t, 100)
	now := time.Unix(1000, 0)
	g := newGatewayIdentity(f, func() time.Time { return now })
	stale := apply(t, g, 0).Header.Get("Authorization")
	now = now.Add(80 * time.Second)
	fresh := apply(t, g, 0).Header.Get("Authorization")
	if fresh == stale {
		t.Fatal("token not refreshed")
	}
	g.Invalidate(0, stale)
	if got := apply(t, g, 0).Header.Get("Authorization"); got != fresh {
		t.Errorf("fresher token evicted: got %q, want %q", got, fresh)
	}
	if got := f.calls.Load(); got != 2 {
		t.Errorf("calls = %d, want 2", got)
	}
}

func TestGatewayIdentityRejectsUnusableLifetime(t *testing.T) {
	for _, lifetime := range []int{0, -5, 30} {
		f := newFakeKeycloak(t, lifetime)
		g := newGatewayIdentity(f, nil)
		req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
		if err := g.Apply(req, 0); err == nil {
			t.Errorf("expires_in %d accepted, want error", lifetime)
		}
	}
}
