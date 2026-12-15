package api_test

import (
	"math"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/trip-service/internal/api"
)

var etaPickup = events.Place{Lat: 37.7749, Lng: -122.4194}

// north returns the point metersN due north of etaPickup.
func north(metersN float64) events.Place {
	return events.Place{Lat: etaPickup.Lat + metersN/111_195, Lng: etaPickup.Lng}
}

func position(at events.Place, status string, updated time.Time) sim.DriverPosition {
	return sim.DriverPosition{Lat: at.Lat, Lng: at.Lng, Status: status, UpdatedAt: updated}
}

// wantETA is the pickup ETA for an idle driver at straight-line distance d:
// the paced drive over the typical road distance plus 3 ticks of dispatch.
func wantETA(d float64) int {
	road := d * sim.PickupRoadFactor
	return int(math.Ceil(road/sim.LegSpeed(road, sim.PickupTarget))) + 3
}

// TestQuoteEtaFromNearestIdleDriver checks that a quote's pickup ETA comes
// from the nearest fresh idle driver, ignoring busy and stale ones, and is
// omitted when there is no such driver.
func TestQuoteEtaFromNearestIdleDriver(t *testing.T) {
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	near, far := north(900), north(2400)

	fleet := api.NewFleet()
	fleet.Set("drv-near", position(near, sim.StatusIdle, now))
	fleet.Set("drv-far", position(far, sim.StatusIdle, now))
	fleet.Set("drv-enroute", position(north(100), sim.StatusEnroute, now))
	fleet.Set("drv-ontrip", position(north(50), sim.StatusOntrip, now))
	fleet.Set("drv-stale", position(north(10), sim.StatusIdle, now.Add(-sim.StaleAfter-time.Second)))
	srv, _ := newQuoteServer(t, now, fleet)

	q := postQuote(t, srv, etaPickup)
	want := wantETA(geo.HaversineMeters(etaPickup, near))
	if q.PickupEtaSeconds == nil {
		t.Fatalf("pickupEtaSeconds missing, want %d", want)
	}
	if *q.PickupEtaSeconds != want {
		t.Errorf("pickupEtaSeconds = %d, want %d (900 m straight line)", *q.PickupEtaSeconds, want)
	}
	// 900 m is 1260 m by typical road: 51 s at the 25 m/s cap, plus 3 s.
	if *q.PickupEtaSeconds != 54 {
		t.Errorf("pickupEtaSeconds = %d, want 54", *q.PickupEtaSeconds)
	}

	fleet.Remove("drv-near")
	fleet.Remove("drv-far")
	if q := postQuote(t, srv, etaPickup); q.PickupEtaSeconds != nil {
		t.Errorf("pickupEtaSeconds = %d with no fresh idle driver, want omitted", *q.PickupEtaSeconds)
	}
}

// TestPickupETANilFleet checks that a Server without a Fleet omits the ETA
// instead of panicking.
func TestPickupETANilFleet(t *testing.T) {
	var f *api.Fleet
	if eta, ok := f.PickupETA(etaPickup, time.Now()); ok {
		t.Fatalf("PickupETA on a nil Fleet = %d, true; want false", eta)
	}
}
