package osrm_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/osrm"
)

// serveFixture returns an httptest server that always responds with the
// given status and fixture's bytes, recorded from a running OSRM instance
// (pkg/osrm/testdata).
func serveFixture(t *testing.T, status int, fixture string) *httptest.Server {
	t.Helper()
	data, err := os.ReadFile("testdata/" + fixture)
	if err != nil {
		t.Fatalf("read fixture %s: %v", fixture, err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(data) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	return srv
}

func serveStatus(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(body)) //nolint:errcheck
	}))
	t.Cleanup(srv.Close)
	return srv
}

var (
	ferryBuilding = events.Place{Lat: 37.7955, Lng: -122.3937, Label: "Ferry Building"}
	unionSquare   = events.Place{Lat: 37.7880, Lng: -122.4075, Label: "Union Square"}
)

func TestClient_Route_ParsesFixture(t *testing.T) {
	srv := serveFixture(t, http.StatusOK, "route.json")
	c := &osrm.Client{BaseURL: srv.URL}

	route, err := c.Route(context.Background(), ferryBuilding, unionSquare)
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if route.DistanceM != 2292.9 {
		t.Errorf("DistanceM = %v, want 2292.9", route.DistanceM)
	}
	if route.DurationS != 302.9 {
		t.Errorf("DurationS = %v, want 302.9", route.DurationS)
	}
	if len(route.Points) != 105 {
		t.Fatalf("len(Points) = %d, want 105", len(route.Points))
	}
	if route.Points[0].Lng != -122.393985 || route.Points[0].Lat != 37.795332 {
		t.Errorf("Points[0] = %+v, want the first fixture coordinate (lng,lat order)", route.Points[0])
	}
}

func TestClient_Nearest_ParsesFixture(t *testing.T) {
	srv := serveFixture(t, http.StatusOK, "nearest.json")
	c := &osrm.Client{BaseURL: srv.URL}

	p, street, err := c.Nearest(context.Background(), ferryBuilding)
	if err != nil {
		t.Fatalf("Nearest: %v", err)
	}
	if street != "The Embarcadero" {
		t.Errorf("street = %q, want %q", street, "The Embarcadero")
	}
	if p.Lng != -122.393985 || p.Lat != 37.795332 {
		t.Errorf("p = %+v, want the fixture's location", p)
	}
}

// TestClient_Route_400NoSegment_ReturnsErrNoRoute uses a fixture captured
// from the running image: requesting a route from a point in the Pacific
// (no nearby road within the pinned extract's radius search) returns OSRM's
// real shape for this failure, 400 with a {"code":"NoSegment",...} body, not
// 200.
func TestClient_Route_400NoSegment_ReturnsErrNoRoute(t *testing.T) {
	srv := serveFixture(t, http.StatusBadRequest, "route_400.json")
	c := &osrm.Client{BaseURL: srv.URL}

	_, err := c.Route(context.Background(), ferryBuilding, unionSquare)
	if !errors.Is(err, osrm.ErrNoRoute) {
		t.Fatalf("err = %v, want ErrNoRoute", err)
	}
}

func TestClient_Route_5xx_ReturnsErrUnavailable(t *testing.T) {
	srv := serveStatus(t, http.StatusInternalServerError, "boom")
	c := &osrm.Client{BaseURL: srv.URL}

	_, err := c.Route(context.Background(), ferryBuilding, unionSquare)
	if !errors.Is(err, osrm.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

// TestClient_Nearest_400NoSegment_ReturnsErrNoRoute uses a fixture captured
// from the running image the same way as the Route test above.
func TestClient_Nearest_400NoSegment_ReturnsErrNoRoute(t *testing.T) {
	srv := serveFixture(t, http.StatusBadRequest, "nearest_400.json")
	c := &osrm.Client{BaseURL: srv.URL}

	_, _, err := c.Nearest(context.Background(), ferryBuilding)
	if !errors.Is(err, osrm.ErrNoRoute) {
		t.Fatalf("err = %v, want ErrNoRoute", err)
	}
}

func TestClient_Nearest_5xx_ReturnsErrUnavailable(t *testing.T) {
	srv := serveStatus(t, http.StatusServiceUnavailable, "boom")
	c := &osrm.Client{BaseURL: srv.URL}

	_, _, err := c.Nearest(context.Background(), ferryBuilding)
	if !errors.Is(err, osrm.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}
