package fleet

import (
	"math"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
)

// Pacing and cadence values, mirrored in two places; keep all three in sync.
// The rider web app copies PickupTarget, TripTarget, minSpeed and maxSpeed
// in web/src/ride/countdown.ts to estimate ETAs before a driver reports a
// moving speed, and the Playwright suite copies PickupTarget, TripTarget,
// Dwell and maxSpeed in web/e2e/helpers.ts (PACING) to bound its stage
// waits.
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
	// IdleWriteEvery is the idle position write cadence. It must stay well
	// under matching's 30s freshness cutoff.
	IdleWriteEvery = 3 * time.Second

	// minSpeed and maxSpeed clamp LegSpeed, which paces PickupTarget,
	// TripTarget and IdleTarget alike. A leg that would need more than
	// maxSpeed to meet its target takes longer instead of driving faster;
	// minSpeed keeps short legs from looking frozen. maxSpeed is a
	// believable mix of city arterials and short highway hops within the
	// service area.
	minSpeed = 4.0
	maxSpeed = 25.0
)

// LegSpeed returns the speed in m/s that covers distanceM in target,
// clamped to [minSpeed, maxSpeed].
func LegSpeed(distanceM float64, target time.Duration) float64 {
	return math.Min(maxSpeed, math.Max(minSpeed, distanceM/target.Seconds()))
}

// path is a polyline a driver travels along.
type path struct {
	pts       []events.Place
	cum       []float64 // cumulative distance at each point
	travelled float64
}

func newPath(pts []events.Place) *path {
	p := &path{pts: pts, cum: make([]float64, len(pts))}
	for i := 1; i < len(pts); i++ {
		p.cum[i] = p.cum[i-1] + geo.HaversineMeters(pts[i-1], pts[i])
	}
	return p
}

func (p *path) length() float64 { return p.cum[len(p.cum)-1] }

// advance moves m meters along the path and returns the new position, the
// heading of the segment it is on and whether the end was reached.
func (p *path) advance(m float64) (pos events.Place, heading float64, done bool) {
	p.travelled += m
	if p.travelled >= p.length() {
		last := p.pts[len(p.pts)-1]
		if len(p.pts) < 2 {
			return last, 0, true
		}
		return last, geo.Bearing(p.pts[len(p.pts)-2], last), true
	}
	i := 1
	for p.cum[i] < p.travelled {
		i++
	}
	a, b := p.pts[i-1], p.pts[i]
	f := (p.travelled - p.cum[i-1]) / (p.cum[i] - p.cum[i-1])
	pos = events.Place{Lat: a.Lat + (b.Lat-a.Lat)*f, Lng: a.Lng + (b.Lng-a.Lng)*f}
	return pos, geo.Bearing(a, b), false
}
