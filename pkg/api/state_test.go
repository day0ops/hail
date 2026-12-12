package api_test

import (
	"testing"

	"github.com/day0ops/hail/pkg/api"
)

// TestTripStateTerminal checks that exactly Completed, Cancelled and
// NoDriverFound end a trip.
func TestTripStateTerminal(t *testing.T) {
	want := map[api.TripState]bool{
		api.TripRequested:      false,
		api.TripDriverAssigned: false,
		api.TripDriverArrived:  false,
		api.TripInProgress:     false,
		api.TripCompleted:      true,
		api.TripCancelled:      true,
		api.TripNoDriverFound:  true,
	}
	for s, terminal := range want {
		if got := s.Terminal(); got != terminal {
			t.Errorf("%s.Terminal() = %v, want %v", s, got, terminal)
		}
	}
}
