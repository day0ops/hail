package fleet

import (
	"log"
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// tripState is what a driver needs to know about a trip, folded from its
// events.
type tripState struct {
	pickup, dropoff events.Place
	driverID        string
	arrived         bool
	started         bool
	terminal        bool
	// startedAt is when TripStarted was recorded (zero if not started).
	startedAt time.Time
}

func foldTrip(evs []events.Envelope) tripState {
	var s tripState
	for _, e := range evs {
		switch e.Type {
		case events.RideRequested:
			if d, err := events.Decode[events.RideRequestedData](e); err == nil {
				s.pickup, s.dropoff = d.Pickup, d.Dropoff
			} else {
				log.Printf("driver-simulator: %v", err)
			}
		case events.DriverAssigned:
			if d, err := events.Decode[events.DriverAssignedData](e); err == nil {
				s.driverID = d.DriverID
			} else {
				log.Printf("driver-simulator: %v", err)
			}
		case events.DriverArrived:
			s.arrived = true
		case events.TripStarted:
			s.arrived, s.started, s.startedAt = true, true, e.OccurredAt
		case events.TripCompleted, events.RideCancelled, events.NoDriverFound:
			s.terminal = true
		}
	}
	return s
}

func isTerminal(typ string) bool {
	return typ == events.TripCompleted || typ == events.RideCancelled || typ == events.NoDriverFound
}

// drivable reports whether driverID still has work on the trip.
func (s tripState) drivable(driverID string) bool {
	return !s.terminal && s.driverID == driverID
}

// applied reports whether cmd's effect is already in the trip's events.
// complete is never "applied" for a live trip: its effect is terminal, which
// already ends the driver's work.
func (s tripState) applied(cmd string) bool {
	switch cmd {
	case cmdArrive:
		return s.arrived
	case cmdStart:
		return s.started
	}
	return false
}
