package fleet

import (
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
)

// IdleWriteEvery is the idle position write cadence. It must stay well
// under sim.StaleAfter, past which matching skips a driver.
const IdleWriteEvery = 3 * time.Second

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
