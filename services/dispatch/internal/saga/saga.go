// Package saga is dispatch's per-trip saga: for one delivery of a
// RideRequested event it calls matching, assigns the driver through
// trip-service, and reports how the consumer should ack or redeliver. The
// saga keeps no state of its own across deliveries: requestedAt comes from
// the event, attempt from JetStream's delivery metadata, and any exclusions
// from a busy driver are only carried within the single delivery that hit
// them.
package saga

import (
	"context"
	"errors"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
)

// Result values reported on Outcome.
const (
	ResultAssigned = "assigned"
	ResultNone     = "none"
	ResultFailed   = "failed"
	ResultNoDriver = "no_driver"
	// ResultSettled is reported when trip-service reports the trip already
	// moved on (cancelled, or assigned by a concurrent delivery) before this
	// Step's own assign landed: there is nothing left for dispatch to do.
	ResultSettled = "settled"
)

// Timing constants. A trip with no candidate is re-matched every 3s and
// given up as no-driver after 30s; any trip still unassigned after 2 min is
// given up regardless.
const (
	noneRetryDelay      = 3 * time.Second
	noCandidateDeadline = 30 * time.Second
	overallDeadline     = 2 * time.Minute
	// busyRematchLimit bounds how many times one Step call re-matches after
	// a driver_busy response, so a run of busy drivers can't spin forever
	// within a single delivery.
	busyRematchLimit = 5
	// busyExhaustedDelay is the nak delay once busyRematchLimit is spent.
	busyExhaustedDelay = 1 * time.Second
)

// ErrTripSettled is returned by Trips.Assign when trip-service reports the
// trip moved on to a state assign no longer applies to (already cancelled,
// or assigned by a different delivery): trip-service's 409
// invalid_transition.
var ErrTripSettled = errors.New("saga: trip already settled")

// Matcher calls matching's POST /match for tripID's pickup, excluding any
// driver already known to be unusable for this trip. driverID is "" when no
// candidate was found.
type Matcher interface {
	Match(ctx context.Context, tripID string, pickup events.Place, exclude []string) (driverID string, eta int, err error)
}

// Trips calls trip-service's dispatch-facing commands.
type Trips interface {
	// Assign calls POST /rides/{id}/assign. busy is true when the driver is
	// already committed to another trip (driver_busy or driver_unavailable):
	// the caller should exclude it and re-match. err is ErrTripSettled when
	// the trip itself has moved on.
	Assign(ctx context.Context, tripID, driverID string, eta int) (busy bool, err error)
	// NoDriver calls POST /rides/{id}/no-driver.
	NoDriver(ctx context.Context, tripID string) error
}

// Outcome reports what Step did and what the consumer should do next: ack
// when Done, otherwise NakWithDelay(RetryAfter).
type Outcome struct {
	Done       bool
	RetryAfter time.Duration
	Result     string
}

// Saga runs one trip's dispatch for a single event delivery.
type Saga struct {
	Matcher Matcher
	Trips   Trips
	// Clock stands in for time.Now, so tests can control elapsed time
	// against requestedAt.
	Clock func() time.Time
}

// Step runs one delivery of tripID's RideRequested. requestedAt is the
// event's occurredAt; attempt is the delivery's NumDelivered (1 on first
// delivery).
func (s *Saga) Step(ctx context.Context, tripID string, pickup events.Place, requestedAt time.Time, attempt int) Outcome {
	now := s.Clock()
	elapsed := now.Sub(requestedAt)

	if elapsed > overallDeadline {
		return s.giveUp(ctx, tripID, attempt)
	}

	var excl []string
	for busyCount := 0; ; busyCount++ {
		driverID, eta, err := s.Matcher.Match(ctx, tripID, pickup, excl)
		if err != nil {
			return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultFailed}
		}
		if driverID == "" {
			if elapsed >= noCandidateDeadline {
				return s.giveUp(ctx, tripID, attempt)
			}
			return Outcome{RetryAfter: noneRetryDelay, Result: ResultNone}
		}

		busy, err := s.Trips.Assign(ctx, tripID, driverID, eta)
		if errors.Is(err, ErrTripSettled) {
			return Outcome{Done: true, Result: ResultSettled}
		}
		if err != nil {
			return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultFailed}
		}
		if !busy {
			return Outcome{Done: true, Result: ResultAssigned}
		}

		excl = append(excl, driverID)
		if busyCount+1 >= busyRematchLimit {
			return Outcome{RetryAfter: busyExhaustedDelay, Result: ResultFailed}
		}
		// Immediate re-match: driver_busy is resolved by trying the next
		// candidate right away, not by waiting out a redelivery.
	}
}

// giveUp calls Trips.NoDriver once the overall deadline or the no-candidate
// deadline has passed. A failure to even record no-driver is retried with
// the same backoff as a matcher failure, since it's the same kind of
// transient trip-service problem.
func (s *Saga) giveUp(ctx context.Context, tripID string, attempt int) Outcome {
	if err := s.Trips.NoDriver(ctx, tripID); err != nil {
		return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultFailed}
	}
	return Outcome{Done: true, Result: ResultNoDriver}
}
