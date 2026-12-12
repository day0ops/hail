package geo_test

import (
	"math/rand"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
)

func TestContainsLandAndWater(t *testing.T) {
	tests := []struct {
		name string
		p    events.Place
		want bool
	}{
		// Land points, including the city's eastern shoreline peninsulas,
		// which have narrow margins against the bay.
		{"Hunters Point", events.Place{Lat: 37.7290, Lng: -122.3760}, true},
		{"shipyard", events.Place{Lat: 37.7300, Lng: -122.3700}, true},
		{"India Basin", events.Place{Lat: 37.7400, Lng: -122.3750}, true},
		{"Candlestick Point", events.Place{Lat: 37.7134, Lng: -122.3860}, true},
		{"Lands End", events.Place{Lat: 37.787, Lng: -122.504}, true},
		{"Pier 39", events.Place{Lat: 37.8087, Lng: -122.4098}, true},
		{"Mission", events.Place{Lat: 37.7599, Lng: -122.4148}, true},
		{"Golden Gate Park", events.Place{Lat: 37.7694, Lng: -122.4862}, true},
		{"Presidio", events.Place{Lat: 37.7989, Lng: -122.4662}, true},
		{"Sunset", events.Place{Lat: 37.7530, Lng: -122.4950}, true},
		{"Ferry Building", events.Place{Lat: 37.7955, Lng: -122.3937}, true},
		{"Twin Peaks", events.Place{Lat: 37.7544, Lng: -122.4477}, true},
		{"Bernal Heights", events.Place{Lat: 37.7430, Lng: -122.4150}, true},
		{"Dogpatch", events.Place{Lat: 37.7600, Lng: -122.3880}, true},
		{"Lake Merced", events.Place{Lat: 37.7270, Lng: -122.4930}, true},

		// Water points, including the bay edges closest to the shoreline.
		{"Bay", events.Place{Lat: 37.80, Lng: -122.36}, false},
		{"Pacific", events.Place{Lat: 37.75, Lng: -122.53}, false},
		{"Alcatraz", events.Place{Lat: 37.8267, Lng: -122.4230}, false},
		{"Golden Gate water", events.Place{Lat: 37.8100, Lng: -122.4770}, false},
		{"Oakland", events.Place{Lat: 37.8044, Lng: -122.2712}, false},
		{"China Basin water", events.Place{Lat: 37.7775, Lng: -122.3800}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := geo.Contains(tt.p); got != tt.want {
				t.Errorf("Contains(%+v) = %v, want %v", tt.p, got, tt.want)
			}
		})
	}
}

func TestRandomPointAlwaysInside(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 1000; i++ {
		p := geo.RandomPoint(r)
		if !geo.Contains(p) {
			t.Fatalf("RandomPoint draw %d = %+v, not inside ServiceArea", i, p)
		}
	}
}

func TestHaversineMeters(t *testing.T) {
	ferryBuilding := events.Place{Lat: 37.7955, Lng: -122.3937}
	unionSquare := events.Place{Lat: 37.7880, Lng: -122.4075}

	d := geo.HaversineMeters(ferryBuilding, unionSquare)
	if d < 1200 || d > 1600 {
		t.Errorf("HaversineMeters(Ferry Building, Union Square) = %v, want in [1200, 1600]", d)
	}
}

func TestBearingRange(t *testing.T) {
	ferryBuilding := events.Place{Lat: 37.7955, Lng: -122.3937}
	unionSquare := events.Place{Lat: 37.7880, Lng: -122.4075}

	b := geo.Bearing(ferryBuilding, unionSquare)
	if b < 0 || b >= 360 {
		t.Errorf("Bearing = %v, want in [0, 360)", b)
	}

	// Union Square is southwest of Ferry Building, so bearing should fall in
	// the 180-315 quadrant (roughly between south and northwest).
	if b < 180 || b > 315 {
		t.Errorf("Bearing(Ferry Building -> Union Square) = %v, want roughly southwest (180-315)", b)
	}
}
