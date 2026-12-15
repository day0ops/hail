// Package trip is the trip aggregate: pure functions that fold a trip's
// event stream into state and decide whether a command produces the next
// event. It performs no I/O; trip-service wraps it with HTTP and the NATS
// event store.
package trip

import (
	"errors"
	"fmt"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
)

// ErrCorruptStream is returned by Fold when evs is not a well-formed trip
// stream: a version gap, a missing or repeated RideRequested, an
// AggregateID mismatch, or an event that is invalid for the state folded
// so far.
var ErrCorruptStream = errors.New("trip: corrupt event stream")

// State is a trip's lifecycle state, shared with every service that reads a
// trip view.
type State = api.TripState

// Trip lifecycle states.
const (
	Requested      = api.TripRequested
	DriverAssigned = api.TripDriverAssigned
	DriverArrived  = api.TripDriverArrived
	InProgress     = api.TripInProgress
	Completed      = api.TripCompleted
	Cancelled      = api.TripCancelled
	NoDriverFound  = api.TripNoDriverFound
)

// Trip is the trip aggregate, folded from its event stream. It is also the
// API view returned to callers.
type Trip struct {
	ID             string                `json:"id"`
	RiderID        string                `json:"riderId"`
	RiderTier      string                `json:"riderTier"`
	Guest          bool                  `json:"guest"`
	Pickup         events.Place          `json:"pickup"`
	Dropoff        events.Place          `json:"dropoff"`
	FareCents      int64                 `json:"fareCents"`
	Currency       string                `json:"currency"`
	PricingVersion string                `json:"pricingVersion"`
	DriverID       string                `json:"driverId,omitempty"`
	Driver         *events.DriverProfile `json:"driver,omitempty"`
	EtaSeconds     int                   `json:"etaSeconds,omitempty"`
	State          State                 `json:"state"`
	Version        uint64                `json:"version"`
	RequestedAt    *time.Time            `json:"requestedAt,omitempty"`
	AssignedAt     *time.Time            `json:"assignedAt,omitempty"`
	StartedAt      *time.Time            `json:"startedAt,omitempty"`
	EndedAt        *time.Time            `json:"endedAt,omitempty"`
}

// allowedFrom returns the states from which eventType may be appended to a
// trip's stream, and whether eventType is known at all. RideRequested is
// special-cased (it starts a stream rather than following one), so its
// states are always empty. Fold and the decision methods both call this,
// so a stream check and a command check can never drift apart.
func allowedFrom(eventType string) (states []State, known bool) {
	switch eventType {
	case events.RideRequested:
		return nil, true
	case events.DriverAssigned:
		return []State{Requested}, true
	case events.DriverArrived:
		return []State{DriverAssigned}, true
	case events.TripStarted:
		return []State{DriverArrived}, true
	case events.TripCompleted:
		return []State{InProgress}, true
	case events.RideCancelled:
		return []State{Requested, DriverAssigned, DriverArrived}, true
	case events.NoDriverFound:
		return []State{Requested}, true
	default:
		return nil, false
	}
}

// inStates reports whether s is one of states.
func inStates(s State, states []State) bool {
	for _, x := range states {
		if s == x {
			return true
		}
	}
	return false
}

// Fold replays evs in order into a Trip. An empty slice yields the zero
// Trip (Version 0). Fold returns ErrCorruptStream, wrapped with context,
// on an unknown event type, a version gap (an envelope whose Version does
// not equal the count of events folded so far, plus one), a first event
// that is not RideRequested, a RideRequested after the first event, an
// AggregateID that does not match the trip's, or an event that is invalid
// for the state folded so far.
func Fold(evs []events.Envelope) (Trip, error) {
	var t Trip
	for i, e := range evs {
		want := t.Version + 1
		if e.Version != want {
			return Trip{}, fmt.Errorf("%w: fold %s: version %d, want %d", ErrCorruptStream, e.Type, e.Version, want)
		}

		states, known := allowedFrom(e.Type)
		if !known {
			return Trip{}, fmt.Errorf("%w: fold: unknown event type %q", ErrCorruptStream, e.Type)
		}
		if e.Type == events.RideRequested {
			if i != 0 {
				return Trip{}, fmt.Errorf("%w: fold: unexpected %s at version %d", ErrCorruptStream, e.Type, e.Version)
			}
		} else {
			if i == 0 {
				return Trip{}, fmt.Errorf("%w: fold: first event is %s, want %s", ErrCorruptStream, e.Type, events.RideRequested)
			}
			if !inStates(t.State, states) {
				return Trip{}, fmt.Errorf("%w: fold %s: invalid from state %q", ErrCorruptStream, e.Type, t.State)
			}
		}
		if t.ID != "" && e.AggregateID != t.ID {
			return Trip{}, fmt.Errorf("%w: fold %s: aggregate id %q, want %q", ErrCorruptStream, e.Type, e.AggregateID, t.ID)
		}

		switch e.Type {
		case events.RideRequested:
			data, err := events.Decode[events.RideRequestedData](e)
			if err != nil {
				return Trip{}, fmt.Errorf("trip: fold %s: %w", e.Type, err)
			}
			t.ID = e.AggregateID
			t.RiderID = data.RiderID
			t.RiderTier = data.RiderTier
			t.Guest = data.Guest
			t.Pickup = data.Pickup
			t.Dropoff = data.Dropoff
			t.FareCents = data.FareCents
			t.Currency = data.Currency
			t.PricingVersion = data.PricingVersion
			t.State = Requested
			requestedAt := e.OccurredAt
			t.RequestedAt = &requestedAt
		case events.DriverAssigned:
			data, err := events.Decode[events.DriverAssignedData](e)
			if err != nil {
				return Trip{}, fmt.Errorf("trip: fold %s: %w", e.Type, err)
			}
			t.DriverID = data.DriverID
			driver := data.Driver
			t.Driver = &driver
			t.EtaSeconds = data.EtaSeconds
			t.State = DriverAssigned
			assignedAt := e.OccurredAt
			t.AssignedAt = &assignedAt
		case events.DriverArrived:
			t.State = DriverArrived
		case events.TripStarted:
			t.State = InProgress
			startedAt := e.OccurredAt
			t.StartedAt = &startedAt
		case events.TripCompleted:
			t.State = Completed
			endedAt := e.OccurredAt
			t.EndedAt = &endedAt
		case events.RideCancelled:
			t.State = Cancelled
			endedAt := e.OccurredAt
			t.EndedAt = &endedAt
		case events.NoDriverFound:
			t.State = NoDriverFound
			endedAt := e.OccurredAt
			t.EndedAt = &endedAt
		}
		t.Version = want
	}
	return t, nil
}

// Summary builds the trip summary carried on a terminal event: t's state as
// of endedAt, with the given travelled distance.
func (t Trip) Summary(endedAt time.Time, distanceM int64) events.TripSummary {
	return events.TripSummary{
		RiderID:        t.RiderID,
		RiderTier:      t.RiderTier,
		Guest:          t.Guest,
		Pickup:         t.Pickup,
		Dropoff:        t.Dropoff,
		FareCents:      t.FareCents,
		Currency:       t.Currency,
		PricingVersion: t.PricingVersion,
		DriverID:       t.DriverID,
		Driver:         t.Driver,
		RequestedAt:    t.RequestedAt,
		AssignedAt:     t.AssignedAt,
		StartedAt:      t.StartedAt,
		EndedAt:        &endedAt,
		DistanceMeters: distanceM,
	}
}
