package trip

import (
	"errors"
	"fmt"
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// Decision errors. trip-service maps ErrAlreadyApplied to 200
// with the current state, ErrInvalidTransition to 409 with the current
// state, and ErrNotOwner to a rejection before any transition is checked.
var (
	ErrAlreadyApplied    = errors.New("trip: transition already applied")
	ErrInvalidTransition = errors.New("trip: invalid transition")
	ErrNotOwner          = errors.New("trip: rider does not own trip")
)

// Request builds the RideRequested event that starts a new trip aggregate
// at version 1. d is validated by the caller before Request is called.
func Request(id string, d events.RideRequestedData, now time.Time) events.Envelope {
	// events.New only fails marshaling data (impossible for this concrete
	// type) or generating the event id; both are unrecoverable here, so we
	// panic rather than thread an error through every caller of Request.
	e, err := events.New(id, 1, events.RideRequested, d, now)
	if err != nil {
		panic(fmt.Sprintf("trip: build RideRequested event: %v", err))
	}
	return e
}

// Assign moves the trip from Requested to DriverAssigned, recording
// driverID, its profile p and the quoted ETA. Repeating the same
// assignment while still DriverAssigned is ErrAlreadyApplied. Any other
// Assign once already DriverAssigned is ErrInvalidTransition, including
// the same driver once the trip has moved on to DriverArrived or later.
func (t Trip) Assign(driverID string, p events.DriverProfile, eta int, now time.Time) (events.Envelope, error) {
	if t.State == DriverAssigned && t.DriverID == driverID {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.DriverAssigned); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	data := events.DriverAssignedData{DriverID: driverID, Driver: p, EtaSeconds: eta}
	e, err := events.New(t.ID, t.Version+1, events.DriverAssigned, data, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.DriverAssigned, err)
	}
	return e, nil
}

// Arrive moves the trip from DriverAssigned to DriverArrived.
func (t Trip) Arrive(now time.Time) (events.Envelope, error) {
	if t.State == DriverArrived {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.DriverArrived); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	e, err := events.New(t.ID, t.Version+1, events.DriverArrived, struct{}{}, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.DriverArrived, err)
	}
	return e, nil
}

// Start moves the trip from DriverArrived to InProgress.
func (t Trip) Start(now time.Time) (events.Envelope, error) {
	if t.State == InProgress {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.TripStarted); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	e, err := events.New(t.ID, t.Version+1, events.TripStarted, struct{}{}, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.TripStarted, err)
	}
	return e, nil
}

// Complete moves the trip from InProgress to Completed, carrying the
// travelled distance, duration and a trip summary built as of now.
func (t Trip) Complete(distanceM, durationS int64, now time.Time) (events.Envelope, error) {
	if t.State == Completed {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.TripCompleted); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	data := events.TripCompletedData{
		Summary:         t.Summary(now, distanceM),
		DistanceMeters:  distanceM,
		DurationSeconds: durationS,
	}
	e, err := events.New(t.ID, t.Version+1, events.TripCompleted, data, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.TripCompleted, err)
	}
	return e, nil
}

// Cancel moves the trip to Cancelled from Requested, DriverAssigned or
// DriverArrived, i.e. any time before InProgress. riderID must be the
// trip's rider; the owner check runs before the transition check so a
// non-owner learns nothing about the trip's state. by identifies the
// caller (e.g. "rider") and is recorded as given.
func (t Trip) Cancel(by, riderID string, now time.Time) (events.Envelope, error) {
	if riderID != t.RiderID {
		return events.Envelope{}, ErrNotOwner
	}
	if t.State == Cancelled {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.RideCancelled); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	data := events.RideCancelledData{Summary: t.Summary(now, 0), By: by}
	e, err := events.New(t.ID, t.Version+1, events.RideCancelled, data, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.RideCancelled, err)
	}
	return e, nil
}

// NoDriver moves the trip from Requested to NoDriverFound, appended by
// dispatch once the no-candidate deadline passes.
func (t Trip) NoDriver(now time.Time) (events.Envelope, error) {
	if t.State == NoDriverFound {
		return events.Envelope{}, ErrAlreadyApplied
	}
	if states, _ := allowedFrom(events.NoDriverFound); !inStates(t.State, states) {
		return events.Envelope{}, ErrInvalidTransition
	}
	data := events.NoDriverFoundData{Summary: t.Summary(now, 0)}
	e, err := events.New(t.ID, t.Version+1, events.NoDriverFound, data, now)
	if err != nil {
		return events.Envelope{}, fmt.Errorf("trip: build %s event: %w", events.NoDriverFound, err)
	}
	return e, nil
}
