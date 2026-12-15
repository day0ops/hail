// Package projection keeps the history store current from RIDES: it writes
// each trip's terminal event and payment outcome into the trip's rides row
// and ignores every other event.
package projection

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

// Durable is the history-service durable consumer name on RIDES.
const Durable = "history-service"

// workerPoolSize bounds concurrent deliveries. Upserts for one trip commute,
// so deliveries need no ordering.
const workerPoolSize = 8

// errPoison marks an event that can never be applied, so it is acked
// rather than redelivered forever.
var errPoison = errors.New("projection: poison event")

// ConsumerConfig returns the durable consumer config Run expects: every
// trip and payment event from the start of RIDES.
func ConsumerConfig() jetstream.ConsumerConfig {
	return natsx.RidesDurableConfig(Durable, "trips.*", "payments.*")
}

// Projector applies RIDES deliveries to Store.
type Projector struct {
	Store *store.Store
}

// Run consumes cons until ctx is done, returning nil, or until consumption
// stops for any other reason, returning an error.
func (p *Projector) Run(ctx context.Context, cons jetstream.Consumer) error {
	if err := natsx.ConsumeWorkers(ctx, cons, workerPoolSize, p.handle); err != nil {
		return fmt.Errorf("projection: %w", err)
	}
	return nil
}

// handle applies one delivery. It acks once the event is applied, or when
// it can never be (poison, or a row Postgres rejects), and naks with backoff
// on any other store error.
func (p *Projector) handle(msg jetstream.Msg) {
	env, _, err := natsx.EnvelopeFromMsg(msg)
	if err != nil {
		log.Printf("history: poison message on %s: %v", msg.Subject(), err)
		natsx.AckBestEffort(msg)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), natsx.StepTimeout)
	err = p.apply(ctx, env)
	cancel()

	switch {
	case err == nil:
		natsx.AckBestEffort(msg)
	case errors.Is(err, errPoison):
		log.Printf("history: %s %s: %v", env.AggregateID, env.Type, err)
		natsx.AckBestEffort(msg)
	case rejectedState(err) != "":
		// Only the SQLSTATE: the error's text can quote rider-supplied values.
		log.Printf("history: ERROR dropping %s %s: postgres rejected the row (SQLSTATE %s)", env.AggregateID, env.Type, rejectedState(err))
		natsx.AckBestEffort(msg)
	default:
		log.Printf("history: %s %s: %v", env.AggregateID, env.Type, err)
		attempt := 1
		if meta, mErr := msg.Metadata(); mErr == nil {
			attempt = int(meta.NumDelivered)
		}
		if nakErr := msg.NakWithDelay(natsx.Backoff(attempt)); nakErr != nil {
			log.Printf("history: %s: nak: %v", env.AggregateID, nakErr)
		}
	}
}

// rejectedState returns the SQLSTATE of err when Postgres rejected the data
// itself (class 22 data exception or 23 integrity violation), which no
// retry can fix, and "" for anything else, such as connection (08),
// resource (53), operator (57), timeout or context errors.
func rejectedState(err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || len(pgErr.Code) != 5 {
		return ""
	}
	switch pgErr.Code[:2] {
	case "22", "23":
		return pgErr.Code
	}
	return ""
}

func (p *Projector) apply(ctx context.Context, env events.Envelope) error {
	switch env.Type {
	case events.TripCompleted:
		data, err := decode[events.TripCompletedData](env)
		if err != nil {
			return err
		}
		return p.terminal(ctx, env, store.StatusCompleted, data.Summary, &data.DurationSeconds)
	case events.RideCancelled:
		data, err := decode[events.RideCancelledData](env)
		if err != nil {
			return err
		}
		return p.terminal(ctx, env, store.StatusCancelled, data.Summary, nil)
	case events.NoDriverFound:
		data, err := decode[events.NoDriverFoundData](env)
		if err != nil {
			return err
		}
		return p.terminal(ctx, env, store.StatusNoDriver, data.Summary, nil)
	case events.PaymentCaptured:
		data, err := decode[events.PaymentCapturedData](env)
		if err != nil {
			return err
		}
		return p.Store.UpsertPayment(ctx, env.AggregateID, store.PaymentPaid, data.ProviderRef)
	case events.PaymentFailed:
		return p.Store.UpsertPayment(ctx, env.AggregateID, store.PaymentFailed, "")
	default:
		return nil
	}
}

// terminal records a terminal event. Its duration is durationSeconds when
// given (completed trips), else the time from request to end.
func (p *Projector) terminal(ctx context.Context, env events.Envelope, status string, s events.TripSummary, durationSeconds *int64) error {
	if s.RequestedAt == nil || s.EndedAt == nil {
		return fmt.Errorf("summary lacks requestedAt or endedAt: %w", errPoison)
	}
	var d int64
	if durationSeconds != nil {
		d = *durationSeconds
	} else {
		d = int64(s.EndedAt.Sub(*s.RequestedAt).Seconds())
	}
	if d < 0 || d > math.MaxInt32 {
		return fmt.Errorf("duration %ds out of range: %w", d, errPoison)
	}
	return p.Store.UpsertTerminal(ctx, env.AggregateID, status, s, d)
}

func decode[T any](env events.Envelope) (T, error) {
	v, err := events.Decode[T](env)
	if err != nil {
		return v, fmt.Errorf("%w: %w", errPoison, err)
	}
	return v, nil
}
