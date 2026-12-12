// Package capture is payment's per-trip logic: for one delivery
// of a TripCompleted event it charges the provider and appends exactly one
// PaymentCaptured or PaymentFailed to payments.<tripId>, reporting how the
// consumer should ack or redeliver.
package capture

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
)

// Failure reasons recorded on PaymentFailed.
const (
	ReasonInvalidAmount       = "invalid_amount"
	ReasonProviderRejected    = "provider_rejected"
	ReasonProviderUnavailable = "provider_unavailable"
)

// Result values reported on Outcome.
const (
	ResultCaptured = "captured"
	ResultFailed   = "failed"
	ResultRecorded = "already_recorded"
	ResultPoison   = "poison"
	ResultRetry    = "retry"
)

// DefaultWindow is how long after the TripCompleted event payment keeps
// retrying a failing provider before recording PaymentFailed.
const DefaultWindow = 2 * time.Minute

// ErrRejected is returned by Charger.Charge when the provider permanently
// refuses the charge (HTTP 400), so retrying cannot help.
var ErrRejected = errors.New("capture: provider rejected charge")

// Charger charges the payment provider, idempotently per tripID.
type Charger interface {
	Charge(ctx context.Context, tripID string, amountCents int64, currency string) (providerRef string, err error)
}

// Appender appends an event to an aggregate subject under an expected last
// subject sequence; natsx.Store implements it.
type Appender interface {
	Append(ctx context.Context, subject string, expectedLastSeq uint64, e events.Envelope) (uint64, error)
}

// Outcome tells the consumer how to settle a delivery.
type Outcome struct {
	// Done means ack the delivery; otherwise nak after RetryAfter.
	Done       bool
	RetryAfter time.Duration
	Result     string
}

// Capturer runs one Step per TripCompleted delivery.
type Capturer struct {
	Charger Charger
	Store   Appender
	Clock   func() time.Time
	// Window bounds provider retries, measured from the event's timestamp.
	Window time.Duration
}

// Step handles one delivery of a TripCompleted envelope. attempt is
// JetStream's 1-based delivery count and only shapes the retry backoff.
func (c *Capturer) Step(ctx context.Context, env events.Envelope, attempt int) Outcome {
	data, err := events.Decode[events.TripCompletedData](env)
	if err != nil {
		log.Printf("payment: poison message: %s %s: %v", env.Type, env.AggregateID, err)
		return Outcome{Done: true, Result: ResultPoison}
	}
	tripID := env.AggregateID
	sum := data.Summary

	// A non-positive fare is an upstream bug that retrying cannot fix.
	if sum.FareCents <= 0 {
		log.Printf("payment: %s: invalid fare %d", tripID, sum.FareCents)
		return c.record(ctx, tripID, attempt, events.PaymentFailed, events.PaymentFailedData{Reason: ReasonInvalidAmount}, ResultFailed)
	}

	ref, err := c.Charger.Charge(ctx, tripID, sum.FareCents, sum.Currency)
	switch {
	case err == nil:
		return c.record(ctx, tripID, attempt, events.PaymentCaptured, events.PaymentCapturedData{
			AmountCents: sum.FareCents, Currency: sum.Currency, ProviderRef: ref,
		}, ResultCaptured)
	case errors.Is(err, ErrRejected):
		log.Printf("payment: %s: %v", tripID, err)
		return c.record(ctx, tripID, attempt, events.PaymentFailed, events.PaymentFailedData{Reason: ReasonProviderRejected}, ResultFailed)
	}

	log.Printf("payment: %s: attempt %d: charge: %v", tripID, attempt, err)
	// An event without a timestamp starts its window now rather than
	// counting as infinitely old.
	if !env.OccurredAt.IsZero() && c.Clock().Sub(env.OccurredAt) > c.Window {
		return c.record(ctx, tripID, attempt, events.PaymentFailed, events.PaymentFailedData{Reason: ReasonProviderUnavailable}, ResultFailed)
	}
	return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultRetry}
}

// record appends the payment outcome at expected sequence 0, so a trip gets
// exactly one: a conflict means an earlier delivery already recorded it.
func (c *Capturer) record(ctx context.Context, tripID string, attempt int, typ string, data any, result string) Outcome {
	e, err := events.New(tripID, 1, typ, data, c.Clock())
	if err != nil {
		log.Printf("payment: %s: build %s: %v", tripID, typ, err)
		return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultRetry}
	}
	_, err = c.Store.Append(ctx, natsx.PaymentSubject(tripID), 0, e)
	switch {
	case err == nil:
		return Outcome{Done: true, Result: result}
	case errors.Is(err, natsx.ErrConflict):
		return Outcome{Done: true, Result: ResultRecorded}
	}
	log.Printf("payment: %s: append %s: %v", tripID, typ, err)
	return Outcome{RetryAfter: natsx.Backoff(attempt), Result: ResultRetry}
}
