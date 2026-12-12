package clients_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/services/dispatch/internal/clients"
	"github.com/day0ops/hail/services/dispatch/internal/saga"
)

func TestMatch_OK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"driverId":"driver-1","etaSeconds":120}`)) //nolint:errcheck
	}))
	defer srv.Close()

	m := &clients.Matching{BaseURL: srv.URL, HTTP: srv.Client()}
	driverID, eta, err := m.Match(t.Context(), "trip-1", events.Place{}, nil)
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if driverID != "driver-1" || eta != 120 {
		t.Fatalf("Match = (%q, %d), want (driver-1, 120)", driverID, eta)
	}
}

func TestMatch_None(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"driverId":""}`)) //nolint:errcheck
	}))
	defer srv.Close()

	m := &clients.Matching{BaseURL: srv.URL, HTTP: srv.Client()}
	driverID, _, err := m.Match(t.Context(), "trip-1", events.Place{}, nil)
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if driverID != "" {
		t.Fatalf("driverID = %q, want empty", driverID)
	}
}

func TestMatch_ServiceUnavailable_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	m := &clients.Matching{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, _, err := m.Match(t.Context(), "trip-1", events.Place{}, nil); err == nil {
		t.Fatal("Match: want error for 503")
	}
}

func TestAssign_OK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	busy, err := c.Assign(t.Context(), "trip-1", "driver-1", 60)
	if err != nil || busy {
		t.Fatalf("Assign = (%v, %v), want (false, nil)", busy, err)
	}
}

func TestAssign_DriverBusy_ReturnsBusyTrue(t *testing.T) {
	for _, code := range []string{"driver_busy", "driver_unavailable"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":{"code":"` + code + `"}}`)) //nolint:errcheck
		}))

		c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
		busy, err := c.Assign(t.Context(), "trip-1", "driver-1", 60)
		srv.Close()
		if err != nil {
			t.Fatalf("code %s: Assign returned err = %v, want nil", code, err)
		}
		if !busy {
			t.Fatalf("code %s: busy = false, want true", code)
		}
	}
}

func TestAssign_TripSettled_ReturnsErrTripSettled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"invalid_transition"}}`)) //nolint:errcheck
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Assign(t.Context(), "trip-1", "driver-1", 60); !errors.Is(err, saga.ErrTripSettled) {
		t.Fatalf("err = %v, want ErrTripSettled", err)
	}
}

// TestAssign_UnrecognizedConflict_ReturnsError checks that a 409 code assign
// never sends is retried as a failure rather than read as settled or busy.
func TestAssign_UnrecognizedConflict_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"trip_conflict"}}`)) //nolint:errcheck
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	busy, err := c.Assign(t.Context(), "trip-1", "driver-1", 60)
	if err == nil || busy || errors.Is(err, saga.ErrTripSettled) {
		t.Fatalf("Assign = (%v, %v), want a plain error", busy, err)
	}
}

// TestTrips_EscapeTripID checks that the trip id is path-escaped, so it can
// never address a different trip-service route.
func TestTrips_EscapeTripID(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Assign(t.Context(), "a/b", "driver-1", 60); err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if err := c.NoDriver(t.Context(), "a/b"); err != nil {
		t.Fatalf("NoDriver: %v", err)
	}
	want := []string{"/rides/a%2Fb/assign", "/rides/a%2Fb/no-driver"}
	if len(paths) != 2 || paths[0] != want[0] || paths[1] != want[1] {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestAssign_TripNotFound_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"trip_not_found"}}`)) //nolint:errcheck
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Assign(t.Context(), "trip-1", "driver-1", 60); err == nil {
		t.Fatal("Assign: want error for 404 trip_not_found")
	}
}

func TestNoDriver_OKAndConflictAreBothDone(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusConflict} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))

		c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
		err := c.NoDriver(t.Context(), "trip-1")
		srv.Close()
		if err != nil {
			t.Fatalf("status %d: NoDriver = %v, want nil", status, err)
		}
	}
}

func TestNoDriver_ServerError_ReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := &clients.Trips{BaseURL: srv.URL, HTTP: srv.Client()}
	if err := c.NoDriver(t.Context(), "trip-1"); err == nil {
		t.Fatal("NoDriver: want error for 500")
	}
}
