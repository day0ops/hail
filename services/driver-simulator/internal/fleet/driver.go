package fleet

import (
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/sim"
)

type phase int

const (
	phaseIdle     phase = iota
	phaseResolve        // assigned a trip, details not loaded yet
	phasePickup         // driving to the pickup
	phaseArrive         // at the pickup, arrive pending
	phaseStart          // dwelling, then start pending
	phaseTrip           // driving to the dropoff
	phaseComplete       // at the dropoff, complete pending
)

// driver is one simulated car. All fields are guarded by Fleet.mu.
type driver struct {
	id      string
	profile events.DriverProfile

	pos     events.Place
	heading float64
	speed   float64
	// seeded is false until pos has been road-snapped; unseeded drivers
	// are neither moved nor published.
	seeded bool

	phase           phase
	tripID          string
	pickup, dropoff events.Place
	dwellUntil      time.Time
	// startedAt and tripDistance describe the trip leg for the complete
	// command body.
	startedAt    time.Time
	tripDistance float64

	// dest is the pending idle cruise destination.
	dest    events.Place
	hasDest bool

	path *path
	leg  float64 // speed of the current path in m/s

	// gen changes whenever the driver's assignment changes, so an in-flight
	// call can tell its result is stale.
	gen       uint64
	lastWrite time.Time
	dirty     bool
}

func (d *driver) assign(tripID string) {
	d.goIdle()
	d.phase, d.tripID = phaseResolve, tripID
}

func (d *driver) goIdle() {
	d.gen++
	d.phase, d.tripID = phaseIdle, ""
	d.path, d.speed, d.hasDest = nil, 0, false
	d.dirty = true
}

// resume sets the phase from the trip's recorded progress.
func (d *driver) resume(s tripState) {
	d.pickup, d.dropoff = s.pickup, s.dropoff
	d.path = nil
	switch {
	case s.started:
		d.phase, d.startedAt = phaseTrip, s.startedAt
	case s.arrived:
		d.phase, d.dwellUntil = phaseStart, time.Time{}
	default:
		d.phase = phasePickup
	}
}

// step moves the driver one tick along its path and reports arrival.
func (d *driver) step() {
	pos, heading, done := d.path.advance(d.leg * sim.TickInterval.Seconds())
	d.pos, d.heading, d.speed = pos, heading, d.leg
	if !done {
		return
	}
	d.path, d.speed = nil, 0
	switch d.phase {
	case phasePickup:
		d.phase = phaseArrive
	case phaseTrip:
		d.phase = phaseComplete
	}
}

// routeTarget returns where the driver's current leg ends and how long it
// should take.
func (d *driver) routeTarget() (events.Place, time.Duration) {
	switch d.phase {
	case phasePickup:
		return d.pickup, sim.PickupTarget
	case phaseTrip:
		return d.dropoff, sim.TripTarget
	}
	return d.dest, sim.IdleTarget
}

func (d *driver) status() string {
	switch d.phase {
	case phaseIdle:
		return sim.StatusIdle
	case phaseTrip, phaseComplete:
		return sim.StatusOntrip
	}
	return sim.StatusEnroute
}

func (d *driver) position(now time.Time) sim.DriverPosition {
	return sim.DriverPosition{
		Lat: d.pos.Lat, Lng: d.pos.Lng,
		Heading: d.heading, Speed: d.speed,
		Status: d.status(), TripID: d.tripID,
		Profile: d.profile, UpdatedAt: now,
	}
}
