package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/day0ops/hail/pkg/api"
)

// sfPickup and sfDropoff are two points inside geo.ServiceArea.
var (
	sfPickup  = `{"lat":37.7749,"lng":-122.4194,"label":"Pickup"}`
	sfDropoff = `{"lat":37.7849,"lng":-122.4094,"label":"Dropoff"}`
)

func postQuote(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/quote", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestQuoteReturnsServingVersion checks that /quote reports the version the
// handler was built with, in both the body and the x-pricing-version
// header.
func TestQuoteReturnsServingVersion(t *testing.T) {
	h := newHandler("v2")
	body := `{"pickup":` + sfPickup + `,"dropoff":` + sfDropoff + `}`

	rec := postQuote(t, h, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Header().Get(versionHeader), "v2"; got != want {
		t.Errorf("%s header = %q, want %q", versionHeader, got, want)
	}

	var resp api.PriceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Version != "v2" {
		t.Errorf("response.Version = %q, want v2", resp.Version)
	}
	if resp.Currency != "USD" {
		t.Errorf("response.Currency = %q, want USD", resp.Currency)
	}
	if resp.FareCents <= 0 {
		t.Errorf("response.FareCents = %d, want > 0", resp.FareCents)
	}
}

// TestQuoteOutsideServiceArea checks that a pickup or dropoff outside the
// service area is rejected with 400 outside_service_area.
func TestQuoteOutsideServiceArea(t *testing.T) {
	h := newHandler("v1")
	// New York, well outside the SF service area.
	outside := `{"lat":40.7128,"lng":-74.0060,"label":"NYC"}`
	body := `{"pickup":` + sfPickup + `,"dropoff":` + outside + `}`

	rec := postQuote(t, h, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("outside_service_area")) {
		t.Errorf("body = %s, want outside_service_area code", rec.Body.String())
	}
}

// TestQuoteInvalidJSON checks that a malformed body is rejected with 400,
// and that the error response still carries x-pricing-version.
func TestQuoteInvalidJSON(t *testing.T) {
	h := newHandler("v1")
	rec := postQuote(t, h, `{"pickup":`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Header().Get(versionHeader), "v1"; got != want {
		t.Errorf("%s header = %q, want %q", versionHeader, got, want)
	}
}

// TestQuoteMethodNotAllowed checks that a non-POST request to /quote gets
// 405 with an Allow header.
func TestQuoteMethodNotAllowed(t *testing.T) {
	h := newHandler("v1")
	req := httptest.NewRequest(http.MethodGet, "/quote", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Header().Get("Allow"), http.MethodPost; got != want {
		t.Errorf("Allow header = %q, want %q", got, want)
	}
}
