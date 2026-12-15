package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
)

// Fleet is an in-memory copy of the driver_positions bucket that quotes
// read their pickup ETA from, so a quote never scans KV or calls matching.
// The zero value is not usable; call NewFleet.
type Fleet struct {
	mu        sync.RWMutex
	positions map[string]sim.DriverPosition
}

// NewFleet returns an empty Fleet. Feed it with Watch.
func NewFleet() *Fleet {
	return &Fleet{positions: map[string]sim.DriverPosition{}}
}

// Set records driverID's latest position.
func (f *Fleet) Set(driverID string, p sim.DriverPosition) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.positions[driverID] = p
}

// Remove forgets driverID.
func (f *Fleet) Remove(driverID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.positions, driverID)
}

// Watch mirrors kv into f until ctx is done. It returns nil on ctx
// cancellation and an error if the watch cannot start or stops on its own.
func (f *Fleet) Watch(ctx context.Context, kv jetstream.KeyValue) error {
	w, err := kv.WatchAll(ctx)
	if err != nil {
		return fmt.Errorf("api: watch %s: %w", natsx.DriverPositionsBucket, err)
	}
	defer func() { _ = w.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-w.Updates():
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("api: watch %s closed unexpectedly", natsx.DriverPositionsBucket)
			}
			if e == nil { // initial values delivered
				continue
			}
			if e.Operation() != jetstream.KeyValuePut {
				f.Remove(e.Key())
				continue
			}
			var p sim.DriverPosition
			if err := json.Unmarshal(e.Value(), &p); err != nil {
				log.Printf("api: poison position %s: %v", e.Key(), err)
				continue
			}
			f.Set(e.Key(), p)
		}
	}
}

// dispatchAllowance covers matching, the assignment and the driver's route
// fetch before the car starts moving.
const dispatchAllowance = 3 * sim.TickInterval

// PickupETA estimates the seconds until the nearest fresh idle driver could
// reach pickup: dispatchAllowance plus the drive over the typical road
// distance (sim.PickupRoadFactor), paced as the simulator drives it and
// rounded up. It reports false when no idle driver has written within
// sim.StaleAfter of now, or f is nil.
func (f *Fleet) PickupETA(pickup events.Place, now time.Time) (int, bool) {
	if f == nil {
		return 0, false
	}
	d, ok := f.nearestIdle(pickup, now)
	if !ok {
		return 0, false
	}
	road := d * sim.PickupRoadFactor
	drive := int(math.Ceil(road / sim.LegSpeed(road, sim.PickupTarget)))
	return drive + int(dispatchAllowance/time.Second), true
}

// nearestIdle returns the straight-line distance in meters from pickup to
// the nearest fresh idle driver, or false if there is none.
func (f *Fleet) nearestIdle(pickup events.Place, now time.Time) (float64, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	nearest := math.Inf(1)
	for _, p := range f.positions {
		if p.Status != sim.StatusIdle || now.Sub(p.UpdatedAt) > sim.StaleAfter {
			continue
		}
		nearest = math.Min(nearest, geo.HaversineMeters(pickup, events.Place{Lat: p.Lat, Lng: p.Lng}))
	}
	return nearest, !math.IsInf(nearest, 1)
}
