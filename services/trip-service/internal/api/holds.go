package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/trip-service/internal/trip"
)

const (
	sweepInterval = time.Minute
	// holdGrace is how old a hold must be before a sweep checks it. A hold is
	// made before its trip event is written, so a new one can have no trip yet.
	holdGrace = 5 * time.Minute
)

// RunSweeper runs SweepHolds every minute until ctx is done. Several replicas
// may run it at once.
func (s *Server) RunSweeper(ctx context.Context) {
	tick := time.NewTicker(sweepInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.SweepHolds(ctx); err != nil && ctx.Err() == nil {
				log.Printf("api: sweep holds: %v", err)
			}
		}
	}
}

// SweepHolds releases the rider and driver holds a crash left behind: those
// whose trip has ended, was never booked or went to another driver. The hold
// of a live trip stays however old it is.
func (s *Server) SweepHolds(ctx context.Context) error {
	return errors.Join(
		s.sweep(ctx, s.ActiveRides, func(t trip.Trip, riderID string) bool {
			return t.Version > 0 && !t.State.Terminal() && t.RiderID == riderID
		}),
		s.sweep(ctx, s.DriverAssignments, assignedToDriver),
	)
}

// sweep releases the holds in res past holdGrace that live rejects. A hold it
// cannot check stays for the next sweep.
func (s *Server) sweep(ctx context.Context, res *kv.Reservations, live func(t trip.Trip, key string) bool) error {
	holds, err := res.Before(ctx, s.Now().Add(-holdGrace))
	if err != nil {
		return err
	}
	var errs []error
	for _, h := range holds {
		t, err := s.loadTrip(ctx, natsx.TripSubject(h.TripID))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if live(t, h.Key) {
			continue
		}
		if err := res.Release(ctx, h.Key, h.TripID); err != nil {
			errs = append(errs, fmt.Errorf("release %s: %w", h.Key, err))
			continue
		}
		log.Printf("api: released a leftover hold of trip %s on %s", h.TripID, h.Key)
	}
	return errors.Join(errs...)
}
