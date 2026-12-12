package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/matching/internal/match"
)

func TestHandleMatch_MethodNotAllowed(t *testing.T) {
	s := &server{version: "v1"}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/match", nil))

	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405, body = %s", rec.Code, rec.Body.String())
	}
	if got, want := rec.Header().Get("Allow"), http.MethodPost; got != want {
		t.Errorf("Allow header = %q, want %q", got, want)
	}
}

func TestHandleMatch_InvalidTripID(t *testing.T) {
	s := &server{version: "v1"}
	body := `{"tripId":"bad id with spaces","pickup":{"lat":37.7749,"lng":-122.4194,"label":"P"}}`
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(body)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_trip_id")) {
		t.Errorf("body = %s, want invalid_trip_id code", rec.Body.String())
	}
}

func TestHandleMatch_PickupOutsideServiceArea(t *testing.T) {
	s := &server{version: "v1"}
	// New York, well outside the SF service area.
	body := `{"tripId":"trip-1","pickup":{"lat":40.7128,"lng":-74.0060,"label":"NYC"}}`
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(body)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("outside_service_area")) {
		t.Errorf("body = %s, want outside_service_area code", rec.Body.String())
	}
}

func TestHandleMatch_InvalidJSON(t *testing.T) {
	s := &server{version: "v1"}
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(`{"tripId":`)))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", rec.Code, rec.Body.String())
	}
}

// slowOSRM returns an httptest server that sleeps delay before answering
// every /route request with a fixed duration, so a test can tell concurrent
// calls (wall time ~= delay) apart from sequential ones (wall time ~=
// delay * call count).
func slowOSRM(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"code": "Ok",
			"routes": []map[string]any{{
				"distance": 500.0,
				"duration": 90.0,
				"geometry": map[string]any{"type": "LineString", "coordinates": [][2]float64{{-122.4194, 37.7749}}},
			}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestShortlistDurations_RunsCallsConcurrently(t *testing.T) {
	// 5 candidates, each taking 300ms: sequential calls would take ~1.5s;
	// concurrent calls should take close to 300ms, well under the 2s shared
	// timeout.
	const delay = 300 * time.Millisecond
	srv := slowOSRM(t, delay)
	s := &server{version: "v2", osrm: &osrm.Client{BaseURL: srv.URL}}

	now := time.Now()
	shortlist := make([]match.Candidate, 5)
	for i := range shortlist {
		shortlist[i] = match.Candidate{
			DriverID: string(rune('a' + i)),
			Position: sim.DriverPosition{Lat: 37.78, Lng: -122.42, Status: sim.StatusIdle, UpdatedAt: now},
		}
	}

	start := time.Now()
	results := s.shortlistDurations(t.Context(), shortlist, events.Place{Lat: 37.7749, Lng: -122.4194})
	elapsed := time.Since(start)

	if elapsed > 3*delay {
		t.Fatalf("shortlistDurations took %v, want well under %v (calls should run concurrently)", elapsed, 3*delay)
	}
	for i, r := range results {
		if r.err != nil {
			t.Errorf("results[%d].err = %v, want nil", i, r.err)
		}
		if r.seconds != 90 {
			t.Errorf("results[%d].seconds = %v, want 90", i, r.seconds)
		}
	}
}
