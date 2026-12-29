package natsx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// followInactiveThreshold bounds how long Follow's ordered consumer lingers
// server-side if its explicit delete on exit does not run.
const followInactiveThreshold = 10 * time.Second

// Follow delivers every RIDES message matching filters to fn in stream
// order, starting at stream sequence fromSeq (0 or 1 for the whole stream),
// through an ephemeral ordered consumer. Before the first delivery it calls
// onStart, if set, with how many matching messages are already pending, so a
// caller can tell an empty backlog from one still to be replayed.
//
// It returns nil once ctx is done, fn's error if fn fails, and an error if
// consumption stops for any other reason.
func Follow(ctx context.Context, js jetstream.JetStream, filters []string, fromSeq uint64, onStart func(pending uint64), fn func(jetstream.Msg) error) error {
	cfg := jetstream.OrderedConsumerConfig{
		FilterSubjects:    filters,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		InactiveThreshold: followInactiveThreshold,
	}
	if fromSeq > 1 {
		cfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		cfg.OptStartSeq = fromSeq
	}

	cons, err := js.OrderedConsumer(ctx, RidesStream, cfg)
	if err != nil {
		return fmt.Errorf("natsx: create follow consumer on %s: %w", RidesStream, err)
	}
	// The ordered consumer may be recreated under a new name, so the name is
	// read at exit. Deletion survives ctx cancellation.
	defer func() {
		name := cons.CachedInfo().Name
		err := js.DeleteConsumer(context.WithoutCancel(ctx), RidesStream, name)
		if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
			log.Printf("natsx: delete follow consumer %s: %v", name, err)
		}
	}()

	if onStart != nil {
		info, err := cons.Info(ctx)
		if err != nil {
			return fmt.Errorf("natsx: follow consumer info: %w", err)
		}
		onStart(info.NumPending)
	}

	iter, err := cons.Messages()
	if err != nil {
		return fmt.Errorf("natsx: start follow: %w", err)
	}
	defer iter.Stop()
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			iter.Stop()
		case <-stopped:
		}
	}()

	for {
		msg, err := iter.Next()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, jetstream.ErrMsgIteratorClosed) {
				return errors.New("natsx: follow iterator closed unexpectedly")
			}
			log.Printf("natsx: follow next: %v", err)
			continue
		}
		if err := fn(msg); err != nil {
			return err
		}
	}
}

// opsBuffer is how many messages FollowOps may fall behind before it loses
// some.
const opsBuffer = 1024

// FollowOps delivers every message published on the OPS subjects from now on
// to fn. OPS is live telemetry, not history, so this is a plain subscription:
// it needs no position in the stream, which a NATS restart empties and counts
// from 1 again. It returns nil once ctx is done and fn's error if fn fails.
func FollowOps(ctx context.Context, nc *nats.Conn, subjects []string, fn func(*nats.Msg) error) error {
	msgs := make(chan *nats.Msg, opsBuffer)
	for _, subject := range subjects {
		sub, err := nc.ChanSubscribe(subject, msgs)
		if err != nil {
			return fmt.Errorf("natsx: subscribe to %s: %w", subject, err)
		}
		defer func() { _ = sub.Unsubscribe() }()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case m := <-msgs:
			if err := fn(m); err != nil {
				return err
			}
		}
	}
}
