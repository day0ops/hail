package preflight_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/preflight"
)

var now = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

type fakeNATS struct{ err error }

func (f fakeNATS) Check(context.Context) error { return f.err }

type fakeHistory struct{ err error }

func (f fakeHistory) DB(context.Context) error { return f.err }

type fakeTrips struct{ last time.Time }

func (f fakeTrips) LastTripEvent() time.Time { return f.last }

type fakeScenarios struct{ views []engine.ScenarioView }

func (f fakeScenarios) List(context.Context) ([]engine.ScenarioView, error) { return f.views, nil }

func gateway(name, programmed string) *unstructured.Unstructured {
	g := &unstructured.Unstructured{}
	g.SetAPIVersion("gateway.networking.k8s.io/v1")
	g.SetKind("Gateway")
	g.SetNamespace("app")
	g.SetName(name)
	g.Object["status"] = map[string]any{"conditions": []any{
		map[string]any{"type": "Accepted", "status": "True"},
		map[string]any{"type": "Programmed", "status": programmed},
	}}
	return g
}

// closingListener accepts and closes every connection at once, as ztunnel
// does when the CNI drops its upstream connection.
func closingListener(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// healthy returns a Checker where every check passes.
func healthy(t *testing.T) *preflight.Checker {
	t.Helper()
	jwks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[{"kid":"a"},{"kid":"b"}]}`))
	}))
	t.Cleanup(jwks.Close)
	fake := kubetest.NewFake()
	fake.Put(gateway("ingress", "True"))
	fake.Put(gateway("waypoint", "True"))
	return &preflight.Checker{
		NATS:      fakeNATS{},
		History:   fakeHistory{},
		Trips:     fakeTrips{last: now.Add(-5 * time.Second)},
		Scenarios: fakeScenarios{views: []engine.ScenarioView{{Name: "canary"}, {Name: "zero-trust"}}},
		Kube:      fake,
		Namespace: "app",
		JWKSURL:   jwks.URL,
		PublicURL: "http://localhost:8080",
		StubAddr:  closingListener(t),
		Now:       func() time.Time { return now },
	}
}

func TestPreflightReportsEachCheck(t *testing.T) {
	names := []string{"nats", "postgres", "keycloak-jwks", "trips-flowing", "scenarios-reverted", "gateways-ready", "public-url", "stub-isolation"}

	r := healthy(t).Run(context.Background())
	if !r.OK {
		t.Fatalf("healthy report not ok: %+v", r.Checks)
	}
	for i, ch := range r.Checks {
		if ch.Name != names[i] || !ch.OK || ch.Detail == "" {
			t.Errorf("check %d = %+v, want %s ok with a detail", i, ch, names[i])
		}
	}

	breaks := map[string]func(t *testing.T, c *preflight.Checker){
		"nats":     func(_ *testing.T, c *preflight.Checker) { c.NATS = fakeNATS{err: errors.New("not connected")} },
		"postgres": func(_ *testing.T, c *preflight.Checker) { c.History = fakeHistory{err: errors.New("status 503")} },
		"keycloak-jwks": func(t *testing.T, c *preflight.Checker) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"keys":[]}`))
			}))
			t.Cleanup(srv.Close)
			c.JWKSURL = srv.URL
		},
		"trips-flowing": func(_ *testing.T, c *preflight.Checker) { c.Trips = fakeTrips{last: now.Add(-61 * time.Second)} },
		"scenarios-reverted": func(_ *testing.T, c *preflight.Checker) {
			c.Scenarios = fakeScenarios{views: []engine.ScenarioView{{Name: "canary", CurrentStep: 2}, {Name: "zero-trust"}}}
		},
		"gateways-ready": func(_ *testing.T, c *preflight.Checker) {
			c.Kube.(*kubetest.Fake).Put(gateway("waypoint", "False"))
		},
		"public-url": func(_ *testing.T, c *preflight.Checker) { c.PublicURL = "http://hail.example.com" },
		"stub-isolation": func(t *testing.T, c *preflight.Checker) {
			srv := httptest.NewTLSServer(http.NotFoundHandler())
			t.Cleanup(srv.Close)
			c.StubAddr = srv.Listener.Addr().String()
		},
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			c := healthy(t)
			breaks[name](t, c)
			r := c.Run(context.Background())
			if r.OK {
				t.Fatal("report ok with a failing check")
			}
			for _, ch := range r.Checks {
				if ch.OK == (ch.Name == name) {
					t.Errorf("check %+v: only %s should fail", ch, name)
				}
			}
		})
	}
}

// TestPreflightNamesBrokenListener checks a listener that fails on its
// certificate fails the check: kgateway still reports the Gateway itself as
// Programmed.
func TestPreflightNamesBrokenListener(t *testing.T) {
	cases := []struct {
		name, https, wantDetail string
		wantOK                  bool
	}{
		{name: "all programmed", https: "True", wantDetail: "ingress, waypoint programmed", wantOK: true},
		{name: "no certificate", https: "False", wantDetail: "not programmed: ingress listener https"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := gateway("ingress", "True")
			var listeners []any
			for name, status := range map[string]string{"http": "True", "redirect": "True", "https": tc.https} {
				listeners = append(listeners, map[string]any{
					"name":       name,
					"conditions": []any{map[string]any{"type": "Programmed", "status": status}},
				})
			}
			g.Object["status"].(map[string]any)["listeners"] = listeners
			c := healthy(t)
			c.Kube.(*kubetest.Fake).Put(g)
			for _, ch := range c.Run(context.Background()).Checks {
				if ch.Name == preflight.CheckGatewaysReady && (ch.OK != tc.wantOK || ch.Detail != tc.wantDetail) {
					t.Errorf("check %+v, want ok %v, detail %q", ch, tc.wantOK, tc.wantDetail)
				}
			}
		})
	}
}

func TestPreflightDetails(t *testing.T) {
	c := healthy(t)
	c.Scenarios = fakeScenarios{views: []engine.ScenarioView{{Name: "canary", CurrentStep: 2}, {Name: "resilience", CurrentStep: -1}}}
	c.Trips = fakeTrips{}
	r := c.Run(context.Background())
	got := map[string]string{}
	for _, ch := range r.Checks {
		got[ch.Name] = ch.Detail
	}
	if got["scenarios-reverted"] != "active: canary (step 2), resilience (step -1)" {
		t.Errorf("scenarios-reverted detail = %q", got["scenarios-reverted"])
	}
	if got["trips-flowing"] != "no trip event since ops-api started or the last reset" {
		t.Errorf("trips-flowing detail = %q", got["trips-flowing"])
	}
}

// slowNATS moves the clock forward while its check runs.
type slowNATS struct{ clock *atomic.Pointer[time.Time] }

func (s slowNATS) Check(context.Context) error {
	later := s.clock.Load().Add(2500 * time.Millisecond)
	s.clock.Store(&later)
	return nil
}

// TestReportAt checks that at is read once the checks have finished, and keeps
// sub-second precision on the wire.
func TestReportAt(t *testing.T) {
	var clock atomic.Pointer[time.Time]
	clock.Store(&now)
	c := healthy(t)
	c.NATS = slowNATS{clock: &clock}
	// The trips check reads the clock concurrently, hence the atomic.
	c.Now = func() time.Time { return *clock.Load() }

	body, err := json.Marshal(c.Run(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if want := `"at":"2026-12-16T10:00:02.5Z"`; !strings.Contains(string(body), want) {
		t.Errorf("report %s: want %s", body, want)
	}
}

func TestPublicURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://localhost":          true,
		"http://localhost:8080":     true,
		"https://hail.example.com":  true,
		"https://10.0.0.5:8443":     true,
		"http://hail.example.com":   false,
		"http://127.0.0.1:8080":     false,
		"http://localhost.evil.com": false,
		"localhost:8080":            false,
		"":                          false,
	} {
		c := healthy(t)
		c.PublicURL = raw
		r := c.Run(context.Background())
		for _, ch := range r.Checks {
			if ch.Name == "public-url" && ch.OK != ok {
				t.Errorf("public-url %q: ok = %v, want %v (%s)", raw, ch.OK, ok, ch.Detail)
			}
		}
	}
}

func TestStubIsolationRefusedDialIsOK(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	c := healthy(t)
	c.StubAddr = addr
	for _, ch := range c.Run(context.Background()).Checks {
		if ch.Name == "stub-isolation" && !ch.OK {
			t.Fatalf("refused dial: %+v", ch)
		}
	}
}

// TestStubIsolationNonTLSAnswerIsReached checks that a listener answering
// with plain HTTP counts as reaching the stub.
func TestStubIsolationNonTLSAnswerIsReached(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("HTTP/1.1 400\r\n\r\n"))
			_ = c.Close()
		}
	}()
	c := healthy(t)
	c.StubAddr = l.Addr().String()
	for _, ch := range c.Run(context.Background()).Checks {
		if ch.Name == "stub-isolation" && ch.OK {
			t.Fatalf("plain HTTP answer counted as isolated: %+v", ch)
		}
	}
}

// TestQuietSpellIsNotAFailure allows the pauses of up to about 45 s that 20
// cars leave between trip events.
func TestQuietSpellIsNotAFailure(t *testing.T) {
	c := healthy(t)
	c.Trips = fakeTrips{last: now.Add(-45 * time.Second)}
	if r := c.Run(context.Background()); !r.OK {
		t.Errorf("preflight fails 45 s after the last trip event: %+v", r.Checks)
	}
}
