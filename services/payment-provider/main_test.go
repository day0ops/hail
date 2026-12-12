package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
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
