//go:build integration

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/fare"
	"github.com/day0ops/hail/pkg/geo"
)

var seededRiders = []string{
	"00000000-0000-0000-0001-000000000001",
	"00000000-0000-0000-0001-000000000002",
	"00000000-0000-0000-0003-000000000001",
}

// seedHours mirrors the generator's hour table, ends included.
var seedHours = map[int]bool{7: true, 8: true, 9: true, 12: true, 13: true, 17: true, 18: true, 19: true, 20: true, 21: true}

func TestSeedMigrationShape(t *testing.T) {
	ctx := context.Background()
	const zone = "Australia/Sydney"
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	_, pool := newStoreIn(t, zone)

	rows, err := pool.Query(ctx, `
		SELECT rider_id, trip_id, guest, status, payment_status,
			pickup_lat, pickup_lng, dropoff_lat, dropoff_lng,
			requested_at, started_at, ended_at, duration_seconds,
			distance_meters, fare_cents, pricing_version,
			driver_name, driver_plate
		FROM rides WHERE trip_id LIKE 'seed-%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	type mix struct{ paid, failed, cancelled, noDriver int }
	counts := map[string]int{}
	mixes := map[string]*mix{}
	for rows.Next() {
		var (
			rider, trip, status, payment, version string
			guest                                 bool
			pLat, pLng, dLat, dLng                float64
			requested, ended                      time.Time
			started                               *time.Time
			duration, distance, cents             int64
			driverName, driverPlate               *string
		)
		if err := rows.Scan(&rider, &trip, &guest, &status, &payment, &pLat, &pLng, &dLat, &dLng,
			&requested, &started, &ended, &duration, &distance, &cents, &version, &driverName, &driverPlate); err != nil {
			t.Fatal(err)
		}
		counts[rider]++
		m := mixes[rider]
		if m == nil {
			m = &mix{}
			mixes[rider] = m
		}

		if guest {
			t.Errorf("%s: guest = true", trip)
		}
		if h := ended.In(loc).Hour(); !seedHours[h] {
			t.Errorf("%s: ended at local hour %d in %s, not in the hour table", trip, h, zone)
		}
		now := time.Now()
		if !ended.Before(now) || ended.Before(now.Add(-42*24*time.Hour)) {
			t.Errorf("%s: ended_at %s outside the last 42 days", trip, ended)
		}
		if !requested.Before(ended) {
			t.Errorf("%s: requested_at %s not before ended_at %s", trip, requested, ended)
		}
		for _, p := range []events.Place{{Lat: pLat, Lng: pLng}, {Lat: dLat, Lng: dLng}} {
			if !geo.Contains(p) {
				t.Errorf("%s: %+v outside the service area", trip, p)
			}
		}
		want, err := fare.Compute(version, float64(distance))
		if err != nil || cents != want {
			t.Errorf("%s: fare %d, want %d (err %v)", trip, cents, want, err)
		}

		switch {
		case status == "completed" && payment == "paid":
			m.paid++
			checkCompleted(t, trip, requested, started, ended, duration, driverName)
		case status == "completed" && payment == "failed":
			m.failed++
			checkCompleted(t, trip, requested, started, ended, duration, driverName)
		case status == "cancelled" && payment == "none":
			m.cancelled++
			if started != nil || driverName == nil || driverPlate == nil {
				t.Errorf("%s: cancelled ride should have a driver and no start", trip)
			}
			checkGapDuration(t, trip, requested, ended, duration)
		case status == "no_driver" && payment == "none":
			m.noDriver++
			if started != nil || driverName != nil {
				t.Errorf("%s: no_driver ride should have no driver and no start", trip)
			}
			checkGapDuration(t, trip, requested, ended, duration)
		default:
			t.Errorf("%s: unexpected status %s payment %s", trip, status, payment)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	for _, rider := range seededRiders {
		if counts[rider] != 15 {
			t.Errorf("rider %s: %d seeded rides, want 15", rider, counts[rider])
		}
		if m := mixes[rider]; m == nil || *m != (mix{12, 1, 1, 1}) {
			t.Errorf("rider %s: mix %+v, want 12 paid, 1 failed, 1 cancelled, 1 no_driver", rider, m)
		}
	}
	if len(counts) != len(seededRiders) {
		t.Errorf("seeded rows for %d riders, want %d", len(counts), len(seededRiders))
	}
}

func checkCompleted(t *testing.T, trip string, requested time.Time, started *time.Time, ended time.Time, duration int64, driver *string) {
	t.Helper()
	if started == nil || driver == nil {
		t.Errorf("%s: completed ride missing start or driver", trip)
		return
	}
	if !requested.Before(*started) || !started.Before(ended) {
		t.Errorf("%s: want requested < started < ended, got %s, %s, %s", trip, requested, started, ended)
	}
	if want := int64(ended.Sub(*started) / time.Second); duration != want {
		t.Errorf("%s: duration %d, want ended - started = %d", trip, duration, want)
	}
}

// checkGapDuration mirrors the projection: rides without a trip duration
// store the requested-to-ended gap.
func checkGapDuration(t *testing.T, trip string, requested, ended time.Time, duration int64) {
	t.Helper()
	if want := int64(ended.Sub(requested) / time.Second); duration != want {
		t.Errorf("%s: duration %d, want ended - requested = %d", trip, duration, want)
	}
}
