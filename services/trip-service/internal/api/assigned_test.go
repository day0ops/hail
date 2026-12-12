package api

import (
	"testing"

	"github.com/day0ops/hail/services/trip-service/internal/trip"
)

// TestAssignedToDriver checks that a driver_assignments reservation stays
// legitimately held for as long as the trip is with that driver and hasn't
// gone terminal, not just at the instant of DriverAssigned.
func TestAssignedToDriver(t *testing.T) {
	const driverID = "driver-1"
	cases := []struct {
		name   string
		state  trip.State
		tripID string
		want   bool
	}{
		{"DriverAssigned, same driver", trip.DriverAssigned, driverID, true},
		{"DriverArrived, same driver", trip.DriverArrived, driverID, true},
		{"InProgress, same driver", trip.InProgress, driverID, true},
		{"Completed, same driver", trip.Completed, driverID, false},
		{"Cancelled, same driver", trip.Cancelled, driverID, false},
		{"NoDriverFound, same driver", trip.NoDriverFound, driverID, false},
		{"DriverAssigned, different driver", trip.DriverAssigned, "driver-2", false},
		{"Requested, no driver yet", trip.Requested, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tp := trip.Trip{DriverID: c.tripID, State: c.state}
			if got := assignedToDriver(tp, driverID); got != c.want {
				t.Errorf("assignedToDriver(state=%s, tripDriver=%q, want driver=%q) = %v, want %v",
					c.state, c.tripID, driverID, got, c.want)
			}
		})
	}
}
