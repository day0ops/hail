package sim

import (
	"math"
	"time"
)

// Simulator pacing, shared by driver-simulator (which drives it),
// trip-service (which estimates pickup ETAs from it) and the Go e2e suite.
// The rider web app copies PickupTarget, TripTarget, MinSpeed and MaxSpeed
// in web/src/ride/countdown.ts, and the Playwright suite copies
// PickupTarget, TripTarget and MaxSpeed in web/e2e/helpers.ts; keep them in
// sync.
const (
	// TickInterval is the simulation step and the position write cadence
	// for drivers on a trip.
	TickInterval = time.Second
	// PickupTarget and TripTarget are the normalized leg durations.
	PickupTarget = 20 * time.Second
	TripTarget   = 60 * time.Second
	// IdleTarget paces idle cruising legs.
	IdleTarget = 120 * time.Second
	// Dwell is the pause between arrive and start so DriverArrived is
	// visible to the rider.
	Dwell = 3 * time.Second

	// MinSpeed and MaxSpeed clamp LegSpeed, in m/s. A leg that would need
	// more than MaxSpeed to meet its target takes longer instead of
	// driving faster; MinSpeed keeps short legs from looking frozen.
	// MaxSpeed is a believable mix of city arterials and short highway hops
	// within the service area.
	MinSpeed = 4.0
	MaxSpeed = 25.0

	// PickupRoadFactor is the typical ratio of road distance to
	// straight-line distance for a pickup leg, used to estimate pickup ETAs:
	// the median over 400 OSRM routes from the nearest of 15 random idle
	// drivers to a random pickup in the service area was 1.44. It is an
	// estimate, not a bound; p90 was 2.29.
	PickupRoadFactor = 1.4
)

// LegSpeed returns the speed in m/s that covers distanceM in target,
// clamped to [MinSpeed, MaxSpeed]. A driver drives a whole leg at this
// speed and publishes it in DriverPosition.Speed.
func LegSpeed(distanceM float64, target time.Duration) float64 {
	return math.Min(MaxSpeed, math.Max(MinSpeed, distanceM/target.Seconds()))
}
