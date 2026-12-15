package api_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/day0ops/hail/services/trip-service/internal/api"
)

// unauthenticatedServer is a zero-dependency Server: every test here hits a
// validation failure before any handler touches Store, Signer or Pricing, so
// none of those fields need to be set.
func unauthenticatedServer() *api.Server {
	return &api.Server{Now: time.Now}
}

func doRequest(h http.Handler, method, path, body string, rider bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader([]byte(body)))
	if rider {
		req.Header.Set("x-rider-id", "rider-1")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestBookInvalidTripID checks that a tripId outside the accepted shape is
// rejected 400 invalid_id before any NATS call.
func TestBookInvalidTripID(t *testing.T) {
	h := unauthenticatedServer().Handler()
	body := `{"tripId":"not a valid id!","quoteToken":"x"}`

	rec := doRequest(h, http.MethodPost, "/rides", body, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_id")) {
		t.Errorf("body = %s, want invalid_id code", rec.Body.String())
	}
}

// TestBookUnauthenticated checks that POST /rides without x-rider-id is
// rejected 401.
func TestBookUnauthenticated(t *testing.T) {
	h := unauthenticatedServer().Handler()
	rec := doRequest(h, http.MethodPost, "/rides", `{"tripId":"t1","quoteToken":"x"}`, false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("unauthenticated")) {
		t.Errorf("body = %s, want unauthenticated code", rec.Body.String())
	}
}

// TestCancelInvalidTripID checks the path-parameter id gets the same
// validation as the body's tripId.
func TestCancelInvalidTripID(t *testing.T) {
	h := unauthenticatedServer().Handler()
	rec := doRequest(h, http.MethodPost, "/rides/bad!id/cancel", `{}`, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
}

// TestAssignInvalidDriverID checks that assign validates driverId, not just
// the trip id in the path.
func TestAssignInvalidDriverID(t *testing.T) {
	h := unauthenticatedServer().Handler()
	body := `{"driverId":"../etc/passwd","etaSeconds":60}`
	rec := doRequest(h, http.MethodPost, "/rides/trip-1/assign", body, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_id")) {
		t.Errorf("body = %s, want invalid_id code", rec.Body.String())
	}
}

// TestAssignNegativeEta checks that a negative etaSeconds is rejected 400
// invalid_body.
func TestAssignNegativeEta(t *testing.T) {
	h := unauthenticatedServer().Handler()
	body := `{"driverId":"driver-1","etaSeconds":-1}`
	rec := doRequest(h, http.MethodPost, "/rides/trip-1/assign", body, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_body")) {
		t.Errorf("body = %s, want invalid_body code", rec.Body.String())
	}
}

// TestCompleteNegativeDistance checks that complete rejects a negative
// distanceMeters/durationSeconds with 400 invalid_body.
func TestCompleteNegativeDistance(t *testing.T) {
	h := unauthenticatedServer().Handler()
	body := `{"distanceMeters":-5,"durationSeconds":60}`
	rec := doRequest(h, http.MethodPost, "/rides/trip-1/complete", body, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_body")) {
		t.Errorf("body = %s, want invalid_body code", rec.Body.String())
	}
}

// TestInvalidBody checks that an unparsable body gets 400 invalid_body
// before any id validation.
func TestInvalidBody(t *testing.T) {
	h := unauthenticatedServer().Handler()
	rec := doRequest(h, http.MethodPost, "/rides/trip-1/complete", `{"distanceMeters":`, false)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_body")) {
		t.Errorf("body = %s, want invalid_body code", rec.Body.String())
	}
}

// TestWrongMethodIsJSON405 checks that a non-POST request to a command route
// gets this API's JSON error shape, not net/http's plain-text default.
func TestWrongMethodIsJSON405(t *testing.T) {
	h := unauthenticatedServer().Handler()
	rec := doRequest(h, http.MethodGet, "/rides", "", false)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Header().Get("Allow"), http.MethodPost; got != want {
		t.Errorf("Allow header = %q, want %q", got, want)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("method_not_allowed")) {
		t.Errorf("body = %s, want method_not_allowed code", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
}

// TestInvalidRiderID checks that an x-rider-id outside the accepted id shape
// is rejected 400 invalid_id at every rider-facing route, before it can
// reach a KV key and surface as a 500.
func TestInvalidRiderID(t *testing.T) {
	h := unauthenticatedServer().Handler()
	routes := map[string]string{
		"/quotes":          `{"pickup":{"lat":37.77,"lng":-122.42},"dropoff":{"lat":37.78,"lng":-122.41}}`,
		"/rides":           `{"tripId":"t1","quoteToken":"x"}`,
		"/rides/t1/cancel": `{}`,
	}
	for path, body := range routes {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
		req.Header.Set("x-rider-id", "rider with spaces")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400, body = %s", path, rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_id")) {
			t.Errorf("%s: body = %s, want invalid_id code", path, rec.Body.String())
		}
	}
}

// TestBookInvalidGuestHeaderRejected checks that an x-rider-guest other than
// "true" or "false" is rejected 400 invalid_identity before any NATS call.
func TestBookInvalidGuestHeaderRejected(t *testing.T) {
	h := unauthenticatedServer().Handler()
	for _, guest := range []string{"TRUE", "1", "yes", "true,true", " "} {
		req := httptest.NewRequest(http.MethodPost, "/rides", bytes.NewReader([]byte(`{"tripId":"t1","quoteToken":"x"}`)))
		req.Header.Set("x-rider-id", "rider-1")
		req.Header.Set("x-rider-guest", guest)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("guest %q: status = %d, want 400, body = %s", guest, rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_identity")) {
			t.Errorf("guest %q: body = %s, want invalid_identity code", guest, rec.Body.String())
		}
	}
}
