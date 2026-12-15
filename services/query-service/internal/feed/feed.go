// Package feed keeps a projection current from NATS: it replays and then
// follows the RIDES stream and watches the driver_positions bucket, and
// reports when both have caught up.
package feed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/query-service/internal/projection"
)

// ReplaySubject is the OPS subject published once when the replay finishes.
const ReplaySubject = "ops.replay"

// ReplayEvent is the ops.replay telemetry payload. Pod names the replica
// that replayed, since every replica publishes its own.
type ReplayEvent struct {
	Replayed   int    `json:"replayed"`
	Total      int    `json:"total"`
	DurationMs int64  `json:"durationMs"`
	Pod        string `json:"pod"`
}

// Feed drives a Projection from NATS.
type Feed struct {
	JS   jetstream.JetStream
	KV   jetstream.KeyValue
	Proj *projection.Projection
	// Pod is this replica's pod name, reported on ops.replay.
	Pod string

	// StartGate, if set, holds back the RIDES consumer until it is closed or
	// the context ends. Tests use it to observe the not-ready state.
	StartGate <-chan struct{}

	ridesCaughtUp atomic.Bool
	positionsSync atomic.Bool
}

// Ready reports whether the RIDES replay is applied and the KV watch has
// delivered its initial values.
func (f *Feed) Ready() bool {
	return f.ridesCaughtUp.Load() && f.positionsSync.Load()
}

// Run follows both sources until ctx is done (returning nil) or either
// stops for any other reason (returning an error).
func (f *Feed) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	errc := make(chan error, 2)
	go func() { errc <- f.followRides(ctx) }()
	go func() { errc <- f.watchPositions(ctx) }()

	err := <-errc
	cancel()
	<-errc
	return err
}

func (f *Feed) followRides(ctx context.Context) error {
	if f.StartGate != nil {
		select {
		case <-f.StartGate:
		case <-ctx.Done():
			return nil
		}
	}
	start := time.Now()

	stream, err := f.JS.Stream(ctx, natsx.RidesStream)
	if err != nil {
		return fmt.Errorf("feed: look up %s: %w", natsx.RidesStream, err)
	}
	state := stream.CachedInfo().State
	total := int(state.Msgs)
	target := state.LastSeq

	var replayed int
	finish := func() {
		if f.ridesCaughtUp.Swap(true) {
			return
		}
		ev := ReplayEvent{Replayed: replayed, Total: total, DurationMs: time.Since(start).Milliseconds(), Pod: f.Pod}
		if err := natsx.Publish(ctx, f.JS, ReplaySubject, ev); err != nil {
			log.Printf("query: publish %s: %v", ReplaySubject, err)
		}
	}
	// A backlog with nothing pending (an empty stream, or every message
	// aged out since the stream lookup) is caught up before any delivery.
	onStart := func(pending uint64) {
		if total == 0 || pending == 0 {
			finish()
		}
	}
	return natsx.Follow(ctx, f.JS, []string{"trips.*", "payments.*"}, 0, onStart, func(msg jetstream.Msg) error {
		if env, _, err := natsx.EnvelopeFromMsg(msg); err != nil {
			log.Printf("query: poison message: %v", err)
		} else {
			f.Proj.Apply(env)
			replayed++
		}

		if f.ridesCaughtUp.Load() {
			return nil
		}
		meta, err := msg.Metadata()
		if err != nil {
			return fmt.Errorf("feed: message metadata: %w", err)
		}
		// NumPending == 0 covers a target that aged out of the stream.
		if meta.Sequence.Stream >= target || meta.NumPending == 0 {
			finish()
		}
		return nil
	})
}

func (f *Feed) watchPositions(ctx context.Context) error {
	w, err := f.KV.WatchAll(ctx)
	if err != nil {
		return fmt.Errorf("feed: watch %s: %w", natsx.DriverPositionsBucket, err)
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
				return errors.New("feed: position watcher closed unexpectedly")
			}
			if e == nil {
				f.positionsSync.Store(true)
				continue
			}
			if e.Operation() != jetstream.KeyValuePut {
				f.Proj.RemovePosition(e.Key())
				continue
			}
			var pos sim.DriverPosition
			if err := json.Unmarshal(e.Value(), &pos); err != nil {
				log.Printf("query: poison position %s: %v", e.Key(), err)
				continue
			}
			f.Proj.SetPosition(e.Key(), pos)
		}
	}
}
