// Package kv holds the reservation logic layered on top of the
// driver_assignments and active_rides KV buckets: locking a
// driver or a rider to exactly one trip.
package kv

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// ErrConflict is returned by Takeover when key changes between reading its
// current holder and the compare-and-swap, meaning a concurrent reserve,
// release or takeover already won the race.
var ErrConflict = errors.New("kv: reservation changed concurrently")

// HeldError is returned by Reserve and Takeover when key is already held by
// a trip other than the one the caller is acting on behalf of.
type HeldError struct {
	Holder string
}

// Error names the trip holding the key.
func (e *HeldError) Error() string {
	return fmt.Sprintf("kv: held by trip %s", e.Holder)
}

// Reservations is a KV-backed atomic reservation of a driver or rider to one
// trip: driver_assignments/<driverId> and active_rides/<riderId> both map a
// key to the tripID currently holding it.
type Reservations struct {
	KV jetstream.KeyValue
}

// Reserve atomically holds key for tripID. If key is unheld, it creates the
// hold. If key already holds tripID, Reserve is a no-op (a double-click or
// retry of the same reservation). If key is held by another trip,
// it returns *HeldError naming that trip.
func (r *Reservations) Reserve(ctx context.Context, key, tripID string) error {
	return r.reserve(ctx, key, tripID, true)
}

// reserve is Reserve's implementation. canRetry allows one retry of Create
// when a concurrent Release races the holder check below, so that race
// surfaces as a clean reserve rather than a spurious error.
func (r *Reservations) reserve(ctx context.Context, key, tripID string, canRetry bool) error {
	if _, err := r.KV.Create(ctx, key, []byte(tripID)); err != nil {
		if !errors.Is(err, jetstream.ErrKeyExists) {
			return fmt.Errorf("kv: reserve %s: %w", key, err)
		}
		entry, getErr := r.KV.Get(ctx, key)
		if errors.Is(getErr, jetstream.ErrKeyNotFound) {
			if canRetry {
				// Create saw key exist, but a concurrent Release deleted it
				// before this Get ran. Retry Create once against the now-
				// empty key instead of failing on a race that has already
				// resolved in our favor.
				return r.reserve(ctx, key, tripID, false)
			}
			return fmt.Errorf("kv: reserve %s: key removed concurrently on retry", key)
		}
		if getErr != nil {
			return fmt.Errorf("kv: read holder of %s: %w", key, getErr)
		}
		if string(entry.Value()) == tripID {
			return nil
		}
		return &HeldError{Holder: string(entry.Value())}
	}
	return nil
}

// Release deletes key only if it currently holds tripID. A key already
// released, or held by a different trip because a concurrent reserve or
// takeover won the race since the caller last checked, is left untouched.
func (r *Reservations) Release(ctx context.Context, key, tripID string) error {
	entry, err := r.KV.Get(ctx, key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("kv: read %s: %w", key, err)
	}
	if string(entry.Value()) != tripID {
		return nil
	}

	if err := r.KV.Delete(ctx, key, jetstream.LastRevision(entry.Revision())); err != nil {
		if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
			// key changed between the Get above and this Delete; whatever
			// holds it now isn't tripID's reservation to release.
			return nil
		}
		return fmt.Errorf("kv: release %s: %w", key, err)
	}
	return nil
}

// Takeover compare-and-swaps key from fromTripID to toTripID, so a
// trip may take over a reservation held by another trip that has since gone
// terminal. It returns *HeldError if key is no longer held by fromTripID,
// ErrConflict if key changed between the holder check and the
// compare-and-swap, and an error wrapping jetstream.ErrKeyNotFound if key
// has no reservation at all.
func (r *Reservations) Takeover(ctx context.Context, key, fromTripID, toTripID string) error {
	entry, err := r.KV.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("kv: read %s: %w", key, err)
	}
	if string(entry.Value()) != fromTripID {
		return &HeldError{Holder: string(entry.Value())}
	}

	if _, err := r.KV.Update(ctx, key, []byte(toTripID), entry.Revision()); err != nil {
		if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
			return ErrConflict
		}
		return fmt.Errorf("kv: takeover %s: %w", key, err)
	}
	return nil
}

// Hold is one reservation: Key is held for TripID.
type Hold struct {
	Key, TripID string
}

// Before returns the holds made before cutoff.
func (r *Reservations) Before(ctx context.Context, cutoff time.Time) ([]Hold, error) {
	lister, err := r.KV.ListKeys(ctx)
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("kv: list holds: %w", err)
	}
	defer lister.Stop() //nolint:errcheck

	var holds []Hold
	for key := range lister.Keys() {
		entry, err := r.KV.Get(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("kv: read holder of %s: %w", key, err)
		}
		if entry.Created().Before(cutoff) {
			holds = append(holds, Hold{Key: key, TripID: string(entry.Value())})
		}
	}
	return holds, nil
}
