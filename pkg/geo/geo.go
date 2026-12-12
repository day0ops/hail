// Package geo holds the San Francisco demo service area and the geometry
// helpers used to seed drivers inside it and to size trips (distance,
// bearing) for dispatch, pacing and trip summaries.
package geo

import (
	"math"
	"math/rand"

	"github.com/day0ops/hail/pkg/events"
)

// earthRadiusMeters is the mean Earth radius used by HaversineMeters.
const earthRadiusMeters = 6371000.0

// Contains reports whether p falls inside ServiceArea, using the standard
// ray-casting point-in-polygon test.
func Contains(p events.Place) bool {
	in := false
	poly := ServiceArea
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		xi, yi := poly[i][0], poly[i][1]
		xj, yj := poly[j][0], poly[j][1]
		if (yi > p.Lat) != (yj > p.Lat) &&
			p.Lng < (xj-xi)*(p.Lat-yi)/(yj-yi)+xi {
			in = !in
		}
	}
	return in
}

// RandomPoint draws a uniformly distributed point inside ServiceArea, using
// rejection sampling over the polygon's bounding box. r is taken as a
// parameter so callers (and tests) can seed it for determinism; r must be
// non-nil.
func RandomPoint(r *rand.Rand) events.Place {
	minLng, minLat, maxLng, maxLat := boundingBox()
	for {
		p := events.Place{
			Lng: minLng + r.Float64()*(maxLng-minLng),
			Lat: minLat + r.Float64()*(maxLat-minLat),
		}
		if Contains(p) {
			return p
		}
	}
}

func boundingBox() (minLng, minLat, maxLng, maxLat float64) {
	minLng, minLat = math.Inf(1), math.Inf(1)
	maxLng, maxLat = math.Inf(-1), math.Inf(-1)
	for _, v := range ServiceArea {
		minLng, maxLng = math.Min(minLng, v[0]), math.Max(maxLng, v[0])
		minLat, maxLat = math.Min(minLat, v[1]), math.Max(maxLat, v[1])
	}
	return minLng, minLat, maxLng, maxLat
}

// HaversineMeters returns the great-circle distance between a and b in
// meters.
func HaversineMeters(a, b events.Place) float64 {
	lat1, lat2 := toRadians(a.Lat), toRadians(b.Lat)
	dLat := toRadians(b.Lat - a.Lat)
	dLng := toRadians(b.Lng - a.Lng)

	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	c := 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
	return earthRadiusMeters * c
}

// Bearing returns the initial compass bearing from a to b, in degrees
// clockwise from north, in [0, 360).
func Bearing(a, b events.Place) float64 {
	lat1, lat2 := toRadians(a.Lat), toRadians(b.Lat)
	dLng := toRadians(b.Lng - a.Lng)

	y := math.Sin(dLng) * math.Cos(lat2)
	x := math.Cos(lat1)*math.Sin(lat2) - math.Sin(lat1)*math.Cos(lat2)*math.Cos(dLng)
	deg := toDegrees(math.Atan2(y, x))
	return math.Mod(deg+360, 360)
}

func toRadians(deg float64) float64 { return deg * math.Pi / 180 }
func toDegrees(rad float64) float64 { return rad * 180 / math.Pi }
