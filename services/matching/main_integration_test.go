//go:build integration

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/testutil"
)

// sfPickup is inside geo.ServiceArea, matching the fixtures other services'
// tests use.
const sfPickupJSON = `{"lat":37.7749,"lng":-122.4194,"label":"Pickup"}`

// fakeOSRM stands in for the self-hosted OSRM service: it returns a fixed
// duration so these tests exercise matching's own wiring, not OSRM's route
// geometry.
func fakeOSRM(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func newTestServer(t *testing.T, version string) *server {
	t.Helper()
	url := testutil.StartNATS(t)
	nc, js, err := natsx.Connect(url, "matching-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	if err := natsx.EnsureInfra(t.Context(), js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}

	positions, err := js.KeyValue(t.Context(), natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", natsx.DriverPositionsBucket, err)
	}
	assignments, err := js.KeyValue(t.Context(), natsx.DriverAssignmentsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", natsx.DriverAssignmentsBucket, err)
	}

	osrmSrv := fakeOSRM(t)
	return &server{
		version:     version,
		positions:   positions,
		assignments: assignments,
		osrm:        &osrm.Client{BaseURL: osrmSrv.URL},
	}
}

func putDriver(t *testing.T, s *server, id string, lat, lng float64) {
	t.Helper()
	pos := sim.DriverPosition{Lat: lat, Lng: lng, Status: sim.StatusIdle, UpdatedAt: time.Now()}
	data, err := json.Marshal(pos)
	if err != nil {
		t.Fatalf("marshal position: %v", err)
	}
	if _, err := s.positions.Put(t.Context(), id, data); err != nil {
		t.Fatalf("put driver_positions/%s: %v", id, err)
	}
}

func TestHandleMatch_ReturnsNearestDriverWithOSRMEta(t *testing.T) {
	s := newTestServer(t, "v1")
	putDriver(t, s, "driver-near", 37.7750, -122.4195)
	putDriver(t, s, "driver-far", 37.85, -122.45)

	body := `{"tripId":"trip-1","pickup":` + sfPickupJSON + `}`
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var resp api.MatchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.DriverID != "driver-near" {
		t.Errorf("DriverID = %q, want %q", resp.DriverID, "driver-near")
	}
	if resp.EtaSeconds != 90 {
		t.Errorf("EtaSeconds = %d, want 90 (the fake OSRM duration)", resp.EtaSeconds)
	}
}

func TestHandleMatch_NoCandidates_ReturnsEmptyDriverID(t *testing.T) {
	s := newTestServer(t, "v1")

	body := `{"tripId":"trip-2","pickup":` + sfPickupJSON + `}`
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var resp api.MatchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.DriverID != "" {
		t.Errorf("DriverID = %q, want empty", resp.DriverID)
	}
}

func TestHandleMatch_ExcludesHeldDriver(t *testing.T) {
	s := newTestServer(t, "v1")
	putDriver(t, s, "driver-held", 37.7750, -122.4195)
	putDriver(t, s, "driver-free", 37.78, -122.42)
	if _, err := s.assignments.Put(t.Context(), "driver-held", []byte("other-trip")); err != nil {
		t.Fatalf("put driver_assignments/driver-held: %v", err)
	}

	body := `{"tripId":"trip-3","pickup":` + sfPickupJSON + `}`
	rec := httptest.NewRecorder()
	s.handleMatch(rec, httptest.NewRequest(http.MethodPost, "/match", bytes.NewBufferString(body)))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", rec.Code, rec.Body.String())
	}
	var resp api.MatchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.DriverID != "driver-free" {
		t.Errorf("DriverID = %q, want %q (the held driver must be skipped)", resp.DriverID, "driver-free")
	}
}
