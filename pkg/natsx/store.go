package natsx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/tracectx"
)

// ErrConflict is returned by (*Store).Append when expectedLastSeq doesn't
// match the subject's actual last sequence, meaning the caller loaded a
// stale view of the aggregate and should reload and re-validate.
var ErrConflict = errors.New("natsx: expected last sequence mismatch")

// ErrSubjectMismatch is returned by EnvelopeFromMsg when an envelope's
// AggregateID differs from the id token of the subject it was stored under.
var ErrSubjectMismatch = errors.New("natsx: envelope aggregate id does not match its subject")

// loadConsumerInactiveThreshold bounds how long Load's ephemeral ordered
// consumer lingers server-side if the explicit delete below doesn't run
// (e.g. the process crashes between consumer creation and cleanup). Without
// this, trip-service loading an aggregate on every command would otherwise
// leave a consumer behind for the server's 5-minute default.
const loadConsumerInactiveThreshold = 10 * time.Second

// Store is the RIDES event store: Load replays one aggregate's events and
// Append writes to it under optimistic concurrency.
type Store struct {
	JS jetstream.JetStream
	// SkipMalformed makes Load log and skip a message that doesn't decode
	// instead of failing, for whole-stream replays where one poison message
	// must not keep a service from starting. A skipped message still counts
	// towards Load's lastSeq.
	SkipMalformed bool
}

// Load reads every event on subject (a trip or payment subject) in stream
// order, using a filtered ordered consumer so replay never pulls in other
// aggregates' events. lastSeq is the RIDES stream sequence of the last
// message read on subject, including one skipped under SkipMalformed; it is
// 0 if subject has no messages yet.
func (s *Store) Load(ctx context.Context, subject string) ([]events.Envelope, uint64, error) {
	cons, err := s.JS.OrderedConsumer(ctx, RidesStream, jetstream.OrderedConsumerConfig{
		FilterSubjects:    []string{subject},
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		InactiveThreshold: loadConsumerInactiveThreshold,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("natsx: create ordered consumer for %s: %w", subject, err)
	}
	// The consumer is ephemeral and only needed for the single replay
	// below, so delete it on every return path instead of leaving it to
	// expire after InactiveThreshold. Deletion runs with ctx detached from
	// cancellation, so a caller that cancels ctx mid-Load still cleans up.
	// The name is already cached from OrderedConsumer's creation response
	// above, so this needs no extra round trip.
	name := cons.CachedInfo().Name
	defer func() {
		delCtx := context.WithoutCancel(ctx)
		if err := s.JS.DeleteConsumer(delCtx, RidesStream, name); err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
			log.Printf("natsx: delete load consumer %s for %s: %v", name, subject, err)
		}
	}()

	// The consumer is created synchronously above, so Info here reports an
	// accurate NumPending before any message has been delivered: an empty
	// subject is detected without starting a pull that would otherwise
	// block waiting for a message that never arrives.
	info, err := cons.Info(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("natsx: consumer info for %s: %w", subject, err)
	}
	if info.NumPending == 0 {
		return nil, 0, nil
	}

	iter, err := cons.Messages()
	if err != nil {
		return nil, 0, fmt.Errorf("natsx: start consuming %s: %w", subject, err)
	}
	defer iter.Stop()

	var (
		evs     []events.Envelope
		lastSeq uint64
	)
	for {
		// The consumer's AckPolicy is AckNone (ordered consumers always
		// use it), so there's no ack to send for each message.
		msg, err := iter.Next(jetstream.NextContext(ctx))
		if err != nil {
			return nil, 0, fmt.Errorf("natsx: read message for %s: %w", subject, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			return nil, 0, fmt.Errorf("natsx: message metadata for %s: %w", subject, err)
		}
		e, _, err := EnvelopeFromMsg(msg)
		switch {
		case err == nil:
			evs = append(evs, e)
		case s.SkipMalformed:
			log.Printf("natsx: skip malformed message %d on %s: %v", meta.Sequence.Stream, msg.Subject(), err)
		default:
			return nil, 0, err
		}
		lastSeq = meta.Sequence.Stream
		// NumPending is how many more messages match the filter after this
		// one; zero means this was the last, so replay is done.
		if meta.NumPending == 0 {
			break
		}
	}
	return evs, lastSeq, nil
}

// Append publishes e to subject with Nats-Expected-Last-Subject-Sequence set
// to expectedLastSeq (0 for an idempotent create), Nats-Msg-Id set to
// events.MsgID(e) as a second line of dedupe, Event-Type set to e.Type, and
// ctx's trace headers, if any. It returns ErrConflict if expectedLastSeq
// doesn't match subject's actual last sequence.
//
// The server checks expected-last-sequence before Nats-Msg-Id, so dedupe
// only engages when expectedLastSeq already matches the current state, i.e.
// the caller reloaded after a conflict and is re-appending an event that
// reload shows is already the subject's last one. In that case Append
// returns the original sequence and no error instead of storing e again.
func (s *Store) Append(ctx context.Context, subject string, expectedLastSeq uint64, e events.Envelope) (uint64, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return 0, fmt.Errorf("natsx: marshal envelope %s: %w", e.ID, err)
	}

	msg := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{}}
	msg.Header.Set(eventTypeHeader, e.Type)
	tracectx.InjectHeader(ctx, msg.Header.Set)

	ack, err := s.JS.PublishMsg(ctx, msg,
		jetstream.WithMsgID(events.MsgID(e)),
		jetstream.WithExpectLastSequenceForSubject(expectedLastSeq, subject),
	)
	if err != nil {
		var apiErr *jetstream.APIError
		if errors.As(err, &apiErr) &&
			(apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
				apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
			return 0, ErrConflict
		}
		return 0, fmt.Errorf("natsx: append to %s: %w", subject, err)
	}
	return ack.Sequence, nil
}

// Publish marshals v as JSON and publishes it to subject (an ops.* subject),
// carrying ctx's trace headers, if any. It's used for OPS telemetry, which
// isn't an aggregate event and so needs no expected-sequence check.
func Publish(ctx context.Context, js jetstream.JetStream, subject string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("natsx: marshal %s payload: %w", subject, err)
	}

	msg := &nats.Msg{Subject: subject, Data: data, Header: nats.Header{}}
	tracectx.InjectHeader(ctx, msg.Header.Set)

	if _, err := js.PublishMsg(ctx, msg); err != nil {
		return fmt.Errorf("natsx: publish %s: %w", subject, err)
	}
	return nil
}

// EnvelopeFromMsg decodes m's JSON payload into an Envelope and returns a
// context carrying m's trace headers (if any), recovered via
// tracectx.FromHeader, so a consumer's processing of m can propagate the
// same trace onward. An envelope whose AggregateID differs from the id token
// of m's trips.<id> or payments.<id> subject is rejected with
// ErrSubjectMismatch.
func EnvelopeFromMsg(m jetstream.Msg) (events.Envelope, context.Context, error) {
	var e events.Envelope
	if err := json.Unmarshal(m.Data(), &e); err != nil {
		return events.Envelope{}, context.Background(), fmt.Errorf("natsx: decode envelope: %w", err)
	}
	if _, id, _ := strings.Cut(m.Subject(), "."); id != e.AggregateID {
		return events.Envelope{}, context.Background(), fmt.Errorf("natsx: envelope %s for %q on %s: %w", e.ID, e.AggregateID, m.Subject(), ErrSubjectMismatch)
	}
	ctx := tracectx.FromHeader(context.Background(), m.Headers().Get)
	return e, ctx, nil
}
