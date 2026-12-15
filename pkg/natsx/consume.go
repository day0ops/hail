package natsx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// DurableAckWait is how long JetStream waits for an ack from a trips.*
// durable consumer before redelivering.
const DurableAckWait = 30 * time.Second

// StepTimeout bounds the handling of one delivery, leaving headroom under
// DurableAckWait for decoding and the ack or nak, so a slow delivery is
// redelivered on JetStream's own schedule rather than racing it.
const StepTimeout = DurableAckWait - 5*time.Second

// durableMaxAckPending bounds how many unacked deliveries the server hands
// out at once. It must be at least the worker count, so a full pool is
// always kept busy.
const durableMaxAckPending = 256

// drainTimeout bounds how long ConsumeWorkers waits for in-flight handlers
// once it stops pulling new messages.
const drainTimeout = 30 * time.Second

const (
	backoffBase = time.Second
	backoffCap  = 5 * time.Second
)

// TripsDurableConfig returns the config of a durable consumer named name
// that sees every trips.* event from the start of RIDES, acks explicitly and
// is redelivered without limit.
func TripsDurableConfig(name string) jetstream.ConsumerConfig {
	return RidesDurableConfig(name, "trips.*")
}

// RidesDurableConfig is TripsDurableConfig for any RIDES subjects matching
// filters.
func RidesDurableConfig(name string, filters ...string) jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        name,
		FilterSubjects: filters,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        DurableAckWait,
		MaxDeliver:     -1,
		MaxAckPending:  durableMaxAckPending,
	}
}

// Backoff is the capped exponential redelivery delay after a failed
// delivery: 1s, 2s, 4s, then 5s. attempt is JetStream's 1-based delivery
// count.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := backoffBase << (attempt - 1)
	if d > backoffCap || d <= 0 {
		return backoffCap
	}
	return d
}

// AckBestEffort acks msg, logging a failure: an unacked delivery is simply
// redelivered, so there is nothing else to do about it.
func AckBestEffort(msg jetstream.Msg) {
	if err := msg.Ack(); err != nil {
		log.Printf("natsx: ack: %v", err)
	}
}

// ConsumeWorkers pulls messages from cons until ctx is done, handing each to
// one of workers goroutines running handle, so one slow message never blocks
// the others. handle must ack or nak every message it is given.
//
// It returns nil only when ctx was canceled. Any other end of the message
// iterator (the consumer was deleted, or the connection closed) is returned
// as an error, so the caller can exit instead of running with nothing left
// consuming. Either way it first waits, at most drainTimeout, for in-flight
// handlers to finish.
func ConsumeWorkers(ctx context.Context, cons jetstream.Consumer, workers int, handle func(jetstream.Msg)) error {
	// A buffered message's AckWait clock is already running, and Stop
	// discards the buffer without a nak, so buffer no more than the pool
	// can take (the library default is 500).
	iter, err := cons.Messages(jetstream.PullMaxMessages(workers))
	if err != nil {
		return fmt.Errorf("natsx: start consuming: %w", err)
	}

	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			iter.Stop()
		case <-stopped:
		}
	}()

	jobs := make(chan jetstream.Msg)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for msg := range jobs {
				handle(msg)
			}
		}()
	}

	// Non-terminal Next errors (e.g. a missed heartbeat) don't close the
	// iterator; the last one is the best explanation if it later closes on
	// its own.
	var lastErr error
	for {
		msg, err := iter.Next()
		if err != nil {
			if errors.Is(err, jetstream.ErrMsgIteratorClosed) {
				break
			}
			log.Printf("natsx: next message: %v", err)
			lastErr = err
			continue
		}
		jobs <- msg
	}
	close(jobs)

	waited := make(chan struct{})
	go func() {
		wg.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(drainTimeout):
		log.Print("natsx: in-flight handlers did not finish in time, stopping anyway")
	}

	if ctx.Err() != nil {
		return nil
	}
	if lastErr != nil {
		return fmt.Errorf("natsx: message iterator closed unexpectedly: %w", lastErr)
	}
	return errors.New("natsx: message iterator closed unexpectedly")
}
