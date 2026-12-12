package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
)

// tripsFilter matches every trip aggregate subject in RIDES.
const tripsFilter = "trips.*"

// NATSStream reads trip events from the RIDES stream.
type NATSStream struct {
	JS jetstream.JetStream
}

// LoadTrip returns every event of one trip in order.
func (s NATSStream) LoadTrip(ctx context.Context, tripID string) ([]events.Envelope, error) {
	evs, _, err := (&natsx.Store{JS: s.JS}).Load(ctx, natsx.TripSubject(tripID))
	return evs, err
}

// LoadAll returns every trip event in stream order and the stream sequence
// of the last message read, skipped ones included (0 if there are none).
// Malformed messages are logged and skipped so one poison message can't make
// startup fail until it ages out.
func (s NATSStream) LoadAll(ctx context.Context) ([]events.Envelope, uint64, error) {
	return (&natsx.Store{JS: s.JS, SkipMalformed: true}).Load(ctx, tripsFilter)
}

// Follow calls fn for every trip event from stream sequence fromSeq on. It
// returns nil when ctx is done and an error if consumption stops for any
// other reason.
func (s NATSStream) Follow(ctx context.Context, fromSeq uint64, fn func(events.Envelope)) error {
	return natsx.Follow(ctx, s.JS, []string{tripsFilter}, fromSeq, nil, func(msg jetstream.Msg) error {
		env, _, err := natsx.EnvelopeFromMsg(msg)
		if err != nil {
			log.Printf("driver-simulator: poison message: %v", err)
			return nil
		}
		fn(env)
		return nil
	})
}

// NATSPositions stores driver positions in the driver_positions KV bucket.
type NATSPositions struct {
	KV jetstream.KeyValue
}

// Put writes p under the driver's ID.
func (n NATSPositions) Put(ctx context.Context, driverID string, p sim.DriverPosition) error {
	b, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("fleet: marshal position %s: %w", driverID, err)
	}
	if _, err := n.KV.Put(ctx, driverID, b); err != nil {
		return fmt.Errorf("fleet: put position %s: %w", driverID, err)
	}
	return nil
}

// Load returns the last stored position of every driver.
func (n NATSPositions) Load(ctx context.Context) (map[string]sim.DriverPosition, error) {
	keys, err := n.KV.Keys(ctx)
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("fleet: list positions: %w", err)
	}
	out := make(map[string]sim.DriverPosition, len(keys))
	for _, k := range keys {
		entry, err := n.KV.Get(ctx, k)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("fleet: get position %s: %w", k, err)
		}
		var p sim.DriverPosition
		if err := json.Unmarshal(entry.Value(), &p); err != nil {
			return nil, fmt.Errorf("fleet: decode position %s: %w", k, err)
		}
		out[k] = p
	}
	return out, nil
}
