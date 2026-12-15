package tracectx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// roundTripFunc adapts a function to http.RoundTripper, for a test double
// that just records the request it was handed.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const (
	testTraceParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	testTraceState  = "congo=t61rcWkgMzE"
)

// TestMiddlewareAndTransportPropagate checks that a traceparent/tracestate
// pair received by server A is copied, unchanged, onto A's outbound call to
// server B.
func TestMiddlewareAndTransportPropagate(t *testing.T) {
	var gotTraceParent, gotTraceState string
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceParent = r.Header.Get(traceParentHeader)
		gotTraceState = r.Header.Get(traceStateHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer serverB.Close()

	client := &http.Client{Transport: Transport(nil)}
	serverA := httptest.NewServer(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, serverB.URL, nil)
		if err != nil {
			t.Errorf("new request: %v", err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("call server B: %v", err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	})))
	defer serverA.Close()

	req, err := http.NewRequest(http.MethodGet, serverA.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set(traceParentHeader, testTraceParent)
	req.Header.Set(traceStateHeader, testTraceState)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("call server A: %v", err)
	}
	defer resp.Body.Close()

	if gotTraceParent != testTraceParent {
		t.Errorf("server B traceparent = %q, want %q", gotTraceParent, testTraceParent)
	}
	if gotTraceState != testTraceState {
		t.Errorf("server B tracestate = %q, want %q", gotTraceState, testTraceState)
	}
}

// TestNoTraceparentNoHeader checks that Transport adds no trace headers when
// the inbound request carried none, instead of e.g. sending empty ones.
func TestNoTraceparentNoHeader(t *testing.T) {
	var sawTraceParent, sawTraceState bool
	serverB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawTraceParent = r.Header[http.CanonicalHeaderKey(traceParentHeader)]
		_, sawTraceState = r.Header[http.CanonicalHeaderKey(traceStateHeader)]
		w.WriteHeader(http.StatusOK)
	}))
	defer serverB.Close()

	client := &http.Client{Transport: Transport(nil)}
	serverA := httptest.NewServer(Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, serverB.URL, nil)
		if err != nil {
			t.Errorf("new request: %v", err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Errorf("call server B: %v", err)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(http.StatusOK)
	})))
	defer serverA.Close()

	resp, err := http.Get(serverA.URL)
	if err != nil {
		t.Fatalf("call server A: %v", err)
	}
	defer resp.Body.Close()

	if sawTraceParent {
		t.Error("server B received a traceparent header, want none")
	}
	if sawTraceState {
		t.Error("server B received a tracestate header, want none")
	}
}

// TestInjectFromHeaderRoundTrip checks that FromHeader followed by
// InjectHeader reproduces the original headers, the round trip natsx needs
// between receiving a NATS message and sending one.
func TestInjectFromHeaderRoundTrip(t *testing.T) {
	headers := map[string]string{
		traceParentHeader: testTraceParent,
		traceStateHeader:  testTraceState,
	}
	ctx := FromHeader(t.Context(), func(k string) string { return headers[k] })

	got := map[string]string{}
	InjectHeader(ctx, func(k, v string) { got[k] = v })

	if got[traceParentHeader] != testTraceParent {
		t.Errorf("traceparent = %q, want %q", got[traceParentHeader], testTraceParent)
	}
	if got[traceStateHeader] != testTraceState {
		t.Errorf("tracestate = %q, want %q", got[traceStateHeader], testTraceState)
	}
}

// TestInjectHeaderNoneWithoutContext checks that InjectHeader is a no-op on
// a plain context carrying no trace headers.
func TestInjectHeaderNoneWithoutContext(t *testing.T) {
	calls := 0
	InjectHeader(t.Context(), func(k, v string) { calls++ })
	if calls != 0 {
		t.Errorf("InjectHeader made %d calls on a bare context, want 0", calls)
	}
}

// TestTransportLeavesCallerRequestUnmodified checks that Transport never
// mutates the *http.Request its caller built; it must hand the base
// RoundTripper a (possibly cloned) copy instead.
func TestTransportLeavesCallerRequestUnmodified(t *testing.T) {
	ctx := context.WithValue(t.Context(), traceContextKey, traceContext{
		traceParent: testTraceParent,
		traceState:  testTraceState,
	})
	req := httptest.NewRequest(http.MethodGet, "http://example.invalid/", nil).WithContext(ctx)
	req.Header.Set("X-Custom", "value")

	rt := Transport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get(traceParentHeader); got != testTraceParent {
			t.Errorf("request handed to base: traceparent = %q, want %q", got, testTraceParent)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}

	if got := req.Header.Get(traceParentHeader); got != "" {
		t.Errorf("caller's request gained a traceparent header: %q", got)
	}
	if got := req.Header.Get("X-Custom"); got != "value" {
		t.Errorf("caller's request X-Custom header = %q, want %q", got, "value")
	}
}

// TestTraceID checks that TraceID extracts the trace id from a valid
// traceparent and returns "" for a missing or malformed one.
func TestTraceID(t *testing.T) {
	cases := map[string]string{
		testTraceParent:    "4bf92f3577b34da6a3ce929d0e0e4736",
		"":                 "",
		"00-short-00f0-01": "",
	}
	for in, want := range cases {
		get := func(string) string { return in }
		if got := TraceID(get); got != want {
			t.Errorf("TraceID(%q) = %q, want %q", in, got, want)
		}
	}
}
