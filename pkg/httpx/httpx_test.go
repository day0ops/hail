package httpx

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestRiderFromMissing checks that a request with no x-rider-id header
// carries no rider identity.
func TestRiderFromMissing(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	_, ok := RiderFrom(req)
	if ok {
		t.Error("RiderFrom ok = true for a request with no x-rider-id header")
	}
}

// TestRiderRoundTrip checks that WithRider followed by RiderFrom reproduces
// the original Rider, the round trip a service does when forwarding the
// caller's identity to another service.
func TestRiderRoundTrip(t *testing.T) {
	want := Rider{ID: "rider-1", Tier: "standard"}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	WithRider(req, want)

	got, ok := RiderFrom(req)
	if !ok {
		t.Fatal("RiderFrom ok = false after WithRider")
	}
	if got != want {
		t.Errorf("RiderFrom = %+v, want %+v", got, want)
	}
}

// TestReadyz503UntilReady checks that NewServer's /readyz reports 503 while
// ready returns false and 200 once it returns true.
func TestReadyz503UntilReady(t *testing.T) {
	ready := false
	srv := NewServer(":0", http.NotFoundHandler(), func() bool { return ready })

	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz before ready = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}

	ready = true
	rec = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("/readyz after ready = %d, want %d", rec.Code, http.StatusOK)
	}
}

// TestMetricsOnlyOnMetricsServer checks that /metrics is served by
// NewMetricsServer and not by NewServer, which hands it to the service.
func TestMetricsOnlyOnMetricsServer(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)

	rec := httptest.NewRecorder()
	NewServer(":0", http.NotFoundHandler(), func() bool { return true }).Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("NewServer /metrics = %d, want %d", rec.Code, http.StatusNotFound)
	}

	rec = httptest.NewRecorder()
	NewMetricsServer(":0").Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "go_goroutines") {
		t.Errorf("NewMetricsServer /metrics = %d, want 200 with Go metrics", rec.Code)
	}
}

// TestMetricsAddr checks the METRICS_PORT default and override.
func TestMetricsAddr(t *testing.T) {
	t.Setenv("METRICS_PORT", "")
	if got := MetricsAddr(); got != ":9102" {
		t.Errorf("MetricsAddr() = %q, want :9102", got)
	}
	t.Setenv("METRICS_PORT", "9999")
	if got := MetricsAddr(); got != ":9999" {
		t.Errorf("MetricsAddr() = %q, want :9999", got)
	}
}

type readJSONTarget struct {
	A int `json:"a"`
}

func newJSONRequest(body string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
}

// TestReadJSONValid checks that a well-formed body decodes successfully.
func TestReadJSONValid(t *testing.T) {
	var got readJSONTarget
	if err := ReadJSON(newJSONRequest(`{"a":1}`), &got); err != nil {
		t.Fatalf("ReadJSON: %v", err)
	}
	if got.A != 1 {
		t.Errorf("A = %d, want 1", got.A)
	}
}

// TestReadJSONTooLarge checks that a body over the 1 MiB limit is rejected
// with ErrBodyTooLarge, so callers can map it to 413.
func TestReadJSONTooLarge(t *testing.T) {
	oversized := `{"a":` + strings.Repeat("1", maxBodyBytes+1) + `}`
	var got readJSONTarget
	err := ReadJSON(newJSONRequest(oversized), &got)
	if !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("ReadJSON error = %v, want errors.Is ErrBodyTooLarge", err)
	}
}

// TestReadJSONUnknownField checks that a field unknown to the target type
// is rejected with ErrInvalidBody, so callers can map it to 400.
func TestReadJSONUnknownField(t *testing.T) {
	var got readJSONTarget
	err := ReadJSON(newJSONRequest(`{"a":1,"b":2}`), &got)
	if !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("ReadJSON error = %v, want errors.Is ErrInvalidBody", err)
	}
}

// TestReadJSONTrailingData checks that a second JSON value (or other
// trailing data) after the decoded one is rejected with ErrInvalidBody.
func TestReadJSONTrailingData(t *testing.T) {
	var got readJSONTarget
	err := ReadJSON(newJSONRequest(`{"a":1}{"a":2}`), &got)
	if !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("ReadJSON error = %v, want errors.Is ErrInvalidBody", err)
	}

	err = ReadJSON(newJSONRequest(`{"a":1} garbage`), &got)
	if !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("ReadJSON error = %v, want errors.Is ErrInvalidBody", err)
	}
}

// TestReadJSONMalformed checks that invalid JSON is rejected with
// ErrInvalidBody.
func TestReadJSONMalformed(t *testing.T) {
	var got readJSONTarget
	err := ReadJSON(newJSONRequest(`{"a":`), &got)
	if !errors.Is(err, ErrInvalidBody) {
		t.Fatalf("ReadJSON error = %v, want errors.Is ErrInvalidBody", err)
	}
}

// TestWriteJSONMarshalFailure checks that WriteJSON falls back to a 500 with
// an ErrorBody when v can't be marshaled.
func TestWriteJSONMarshalFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	// A channel can never be marshaled to JSON.
	WriteJSON(rec, http.StatusOK, map[string]any{"bad": make(chan int)})

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`{"error":{"code":"internal"`)) {
		t.Errorf("body = %s, want an ErrorBody", rec.Body.String())
	}
}

// TestClientTimeout checks that Client bounds every outbound call at 10s.
func TestClientTimeout(t *testing.T) {
	if got, want := Client().Timeout, 10*time.Second; got != want {
		t.Errorf("Client().Timeout = %v, want %v", got, want)
	}
}

// TestClientIdleConnsPerHost checks that the shared transport keeps enough
// idle connections per host for a worker pool.
func TestClientIdleConnsPerHost(t *testing.T) {
	if got := baseTransport.MaxIdleConnsPerHost; got != maxIdleConnsPerHost {
		t.Errorf("MaxIdleConnsPerHost = %d, want %d", got, maxIdleConnsPerHost)
	}
}

// Envoy keeps an idle upstream connection for an hour. A server that closes
// first can drop a request the proxy has just sent on it, which the caller
// sees as a 503.
func TestServerOutlastsTheProxysIdleConnections(t *testing.T) {
	srv := NewServer(":0", http.NotFoundHandler(), func() bool { return true })
	if srv.IdleTimeout <= time.Hour {
		t.Errorf("IdleTimeout %v, want more than the proxies' 1h", srv.IdleTimeout)
	}
}
