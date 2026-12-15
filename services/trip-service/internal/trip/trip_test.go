package trip_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/services/trip-service/internal/trip"
)

var (
	pickup  = events.Place{Lat: 37.7955, Lng: -122.3937, Label: "Ferry Building"}
	dropoff = events.Place{Lat: 37.7749, Lng: -122.4194, Label: "City Hall"}
	driver  = events.DriverProfile{Name: "Alex", Rating: 4.9, Car: "Prius", Color: "Blue", Plate: "7ABC123"}
)

func sampleRequest() events.RideRequestedData {
	return events.RideRequestedData{
		RiderID: "rider-1", RiderTier: "gold", Guest: true,
		Pickup: pickup, Dropoff: dropoff,
		FareCents: 1250, Currency: "USD", PricingVersion: "v1",
	}
}

func mustFold(t *testing.T, evs []events.Envelope) trip.Trip {
	t.Helper()
	tr, err := trip.Fold(evs)
	if err != nil {
		t.Fatalf("Fold: %v", err)
	}
	return tr
}

// buildTrip returns a Trip in state, by folding the event sequence that
// naturally reaches it, and the events folded so far.
func buildTrip(t *testing.T, state trip.State) (trip.Trip, []events.Envelope) {
	t.Helper()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	evs := []events.Envelope{trip.Request("trip-1", sampleRequest(), now)}
	tr := mustFold(t, evs)
	if state == trip.Requested {
		return tr, evs
	}

	e, err := tr.Assign("driver-1", driver, 300, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	evs = append(evs, e)
	tr = mustFold(t, evs)
	if state == trip.DriverAssigned {
		return tr, evs
	}

	switch state {
	case trip.Cancelled:
		e, err = tr.Cancel("rider", tr.RiderID, now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		return mustFold(t, append(evs, e)), append(evs, e)
	case trip.NoDriverFound:
		// NoDriverFound only follows Requested; rebuild from there.
		reqEvs := evs[:1]
		e, err = mustFold(t, reqEvs).NoDriver(now.Add(2 * time.Minute))
		if err != nil {
			t.Fatalf("NoDriver: %v", err)
		}
		return mustFold(t, append(reqEvs, e)), append(reqEvs, e)
	}

	e, err = tr.Arrive(now.Add(2 * time.Minute))
	if err != nil {
		t.Fatalf("Arrive: %v", err)
	}
	evs = append(evs, e)
	tr = mustFold(t, evs)
	if state == trip.DriverArrived {
		return tr, evs
	}

	e, err = tr.Start(now.Add(3 * time.Minute))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	evs = append(evs, e)
	tr = mustFold(t, evs)
	if state == trip.InProgress {
		return tr, evs
	}

	e, err = tr.Complete(5000, 600, now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	evs = append(evs, e)
	tr = mustFold(t, evs)
	if state == trip.Completed {
		return tr, evs
	}

	t.Fatalf("buildTrip: unhandled state %q", state)
	return trip.Trip{}, nil
}

// allStates lists every state buildTrip can produce, plus the zero Trip
// (empty State), covering every state a decision can be called from.
var allStates = []trip.State{
	"", trip.Requested, trip.DriverAssigned, trip.DriverArrived,
	trip.InProgress, trip.Completed, trip.Cancelled, trip.NoDriverFound,
}

func tripInState(t *testing.T, state trip.State) trip.Trip {
	t.Helper()
	if state == "" {
		return trip.Trip{}
	}
	tr, _ := buildTrip(t, state)
	return tr
}

func TestHappyPathFoldsToCompleted(t *testing.T) {
	_, evs := buildTrip(t, trip.Completed)
	tr := mustFold(t, evs)

	if tr.State != trip.Completed {
		t.Fatalf("State = %q, want %q", tr.State, trip.Completed)
	}
	if tr.Version != 5 {
		t.Errorf("Version = %d, want 5", tr.Version)
	}
	if !tr.State.Terminal() {
		t.Errorf("Completed.Terminal() = false, want true")
	}
}

func TestAssignInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		if state == trip.Requested {
			continue
		}
		t.Run(string(state), func(t *testing.T) {
			tr := tripInState(t, state)
			if _, err := tr.Assign("driver-2", driver, 300, now); !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("Assign in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestAssignSameDriverAlreadyApplied(t *testing.T) {
	tr := tripInState(t, trip.DriverAssigned)
	_, err := tr.Assign("driver-1", driver, 300, time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("Assign same driver again: err = %v, want ErrAlreadyApplied", err)
	}
}

// TestAssignSameDriverAfterProgressIsInvalidTransition pins that
// ErrAlreadyApplied only applies while still DriverAssigned: once the trip
// has moved on, even assigning the same driver is ErrInvalidTransition.
func TestAssignSameDriverAfterProgressIsInvalidTransition(t *testing.T) {
	tr := tripInState(t, trip.DriverArrived)
	_, err := tr.Assign("driver-1", driver, 300, time.Now())
	if !errors.Is(err, trip.ErrInvalidTransition) {
		t.Errorf("Assign same driver in DriverArrived: err = %v, want ErrInvalidTransition", err)
	}
}

func TestArriveInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		if state == trip.DriverAssigned || state == trip.DriverArrived {
			continue
		}
		t.Run(string(state)+"_or_zero", func(t *testing.T) {
			tr := tripInState(t, state)
			_, err := tr.Arrive(now)
			if !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("Arrive in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestArriveAlreadyApplied(t *testing.T) {
	tr := tripInState(t, trip.DriverArrived)
	_, err := tr.Arrive(time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("repeating Arrive: err = %v, want ErrAlreadyApplied", err)
	}
}

func TestStartInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		if state == trip.DriverArrived || state == trip.InProgress {
			continue
		}
		t.Run(string(state)+"_or_zero", func(t *testing.T) {
			tr := tripInState(t, state)
			_, err := tr.Start(now)
			if !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("Start in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestStartAlreadyApplied(t *testing.T) {
	tr := tripInState(t, trip.InProgress)
	_, err := tr.Start(time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("repeating Start: err = %v, want ErrAlreadyApplied", err)
	}
}

func TestCompleteInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		if state == trip.InProgress || state == trip.Completed {
			continue
		}
		t.Run(string(state)+"_or_zero", func(t *testing.T) {
			tr := tripInState(t, state)
			_, err := tr.Complete(5000, 600, now)
			if !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("Complete in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestCompleteAlreadyApplied(t *testing.T) {
	tr := tripInState(t, trip.Completed)
	_, err := tr.Complete(5000, 600, time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("repeating Complete: err = %v, want ErrAlreadyApplied", err)
	}
}

func TestNoDriverInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		if state == trip.Requested || state == trip.NoDriverFound {
			continue
		}
		t.Run(string(state)+"_or_zero", func(t *testing.T) {
			tr := tripInState(t, state)
			_, err := tr.NoDriver(now)
			if !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("NoDriver in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestNoDriverAlreadyApplied(t *testing.T) {
	tr := tripInState(t, trip.NoDriverFound)
	_, err := tr.NoDriver(time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("repeating NoDriver: err = %v, want ErrAlreadyApplied", err)
	}
}

func TestCancelAllowedBeforeInProgress(t *testing.T) {
	for _, state := range []trip.State{trip.Requested, trip.DriverAssigned, trip.DriverArrived} {
		t.Run(string(state), func(t *testing.T) {
			tr := tripInState(t, state)
			e, err := tr.Cancel("rider", tr.RiderID, time.Now())
			if err != nil {
				t.Fatalf("Cancel in %q: unexpected error: %v", state, err)
			}
			if e.Type != events.RideCancelled {
				t.Errorf("event type = %q, want RideCancelled", e.Type)
			}
		})
	}
}

func TestCancelInvalidTransitions(t *testing.T) {
	now := time.Now()
	for _, state := range allStates {
		switch state {
		case trip.Requested, trip.DriverAssigned, trip.DriverArrived, trip.Cancelled:
			continue
		}
		t.Run(string(state)+"_or_zero", func(t *testing.T) {
			tr := tripInState(t, state)
			_, err := tr.Cancel("rider", tr.RiderID, now)
			if !errors.Is(err, trip.ErrInvalidTransition) {
				t.Errorf("Cancel in %q: err = %v, want ErrInvalidTransition", state, err)
			}
		})
	}
}

func TestCancelAlreadyAppliedByOwner(t *testing.T) {
	tr := tripInState(t, trip.Cancelled)
	_, err := tr.Cancel("rider", tr.RiderID, time.Now())
	if !errors.Is(err, trip.ErrAlreadyApplied) {
		t.Errorf("repeating Cancel by owner: err = %v, want ErrAlreadyApplied", err)
	}
}

func TestCancelByNonOwnerIsNotOwner(t *testing.T) {
	tr := tripInState(t, trip.Requested)
	_, err := tr.Cancel("rider", "someone-else", time.Now())
	if !errors.Is(err, trip.ErrNotOwner) {
		t.Errorf("Cancel by non-owner: err = %v, want ErrNotOwner", err)
	}
}

func TestCancelByNonOwnerChecksOwnershipBeforeState(t *testing.T) {
	// Even in a state where the transition would otherwise be invalid, a
	// non-owner must learn nothing beyond ErrNotOwner.
	tr := tripInState(t, trip.InProgress)
	_, err := tr.Cancel("rider", "someone-else", time.Now())
	if !errors.Is(err, trip.ErrNotOwner) {
		t.Errorf("Cancel by non-owner in InProgress: err = %v, want ErrNotOwner", err)
	}
}

// assertSummary checks the fields every terminal summary must carry,
// regardless of which terminal event produced it.
func assertSummary(t *testing.T, s events.TripSummary, tr trip.Trip, wantEndedAt time.Time, wantDistance int64, wantDriver bool) {
	t.Helper()
	if !tr.Guest || !s.Guest {
		t.Errorf("Guest: trip %v, summary %v, want both true from sampleRequest", tr.Guest, s.Guest)
	}
	if s.FareCents != tr.FareCents {
		t.Errorf("Summary.FareCents = %d, want %d", s.FareCents, tr.FareCents)
	}
	if s.Pickup.Label != pickup.Label || s.Dropoff.Label != dropoff.Label {
		t.Errorf("Summary pickup/dropoff labels = %q/%q, want %q/%q", s.Pickup.Label, s.Dropoff.Label, pickup.Label, dropoff.Label)
	}
	if wantDriver {
		if s.Driver == nil || s.Driver.Name != driver.Name {
			t.Errorf("Summary.Driver = %+v, want %+v", s.Driver, driver)
		}
	} else if s.Driver != nil {
		t.Errorf("Summary.Driver = %+v, want nil", s.Driver)
	}
	if s.EndedAt == nil || !s.EndedAt.Equal(wantEndedAt) {
		t.Errorf("Summary.EndedAt = %v, want %v", s.EndedAt, wantEndedAt)
	}
	if s.DistanceMeters != wantDistance {
		t.Errorf("Summary.DistanceMeters = %d, want %d", s.DistanceMeters, wantDistance)
	}
}

func TestTerminalEventsCarrySummary(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("TripCompleted", func(t *testing.T) {
		tr := tripInState(t, trip.InProgress)
		endedAt := now.Add(10 * time.Minute)
		e, err := tr.Complete(5000, 600, endedAt)
		if err != nil {
			t.Fatalf("Complete: %v", err)
		}
		data, err := events.Decode[events.TripCompletedData](e)
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		assertSummary(t, data.Summary, tr, endedAt, 5000, true)
		if data.Summary.RequestedAt == nil || data.Summary.AssignedAt == nil || data.Summary.StartedAt == nil {
			t.Errorf("Summary timestamps missing: %+v", data.Summary)
		}
	})

	t.Run("RideCancelled", func(t *testing.T) {
		tr := tripInState(t, trip.DriverAssigned)
		endedAt := now.Add(5 * time.Minute)
		e, err := tr.Cancel("rider", tr.RiderID, endedAt)
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		data, err := events.Decode[events.RideCancelledData](e)
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		assertSummary(t, data.Summary, tr, endedAt, 0, true)
		if data.By != "rider" {
			t.Errorf("By = %q, want %q", data.By, "rider")
		}
	})

	t.Run("NoDriverFound", func(t *testing.T) {
		tr := tripInState(t, trip.Requested)
		endedAt := now.Add(30 * time.Second)
		e, err := tr.NoDriver(endedAt)
		if err != nil {
			t.Fatalf("NoDriver: %v", err)
		}
		data, err := events.Decode[events.NoDriverFoundData](e)
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		assertSummary(t, data.Summary, tr, endedAt, 0, false)
	})
}

func TestFoldRejectsUnknownEventType(t *testing.T) {
	e := events.Envelope{ID: "x", Type: "Bogus", AggregateID: "trip-1", Version: 1, OccurredAt: time.Now()}
	if _, err := trip.Fold([]events.Envelope{e}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with unknown event type: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldRejectsVersionGap(t *testing.T) {
	e1 := trip.Request("trip-1", sampleRequest(), time.Now())
	e2 := e1
	e2.Version = 3 // skip version 2
	if _, err := trip.Fold([]events.Envelope{e1, e2}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with version gap: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldEmptyYieldsZeroTrip(t *testing.T) {
	tr := mustFold(t, nil)
	if tr.Version != 0 || tr.State != "" {
		t.Errorf("Fold(nil) = %+v, want zero Trip", tr)
	}
}

func TestFoldRejectsFirstEventNotRideRequested(t *testing.T) {
	e := events.Envelope{ID: "x", Type: events.DriverArrived, AggregateID: "trip-1", Version: 1, OccurredAt: time.Now()}
	if _, err := trip.Fold([]events.Envelope{e}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with non-RideRequested first event: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldRejectsRepeatedRideRequested(t *testing.T) {
	e1 := trip.Request("trip-1", sampleRequest(), time.Now())
	e2 := trip.Request("trip-1", sampleRequest(), time.Now())
	e2.Version = 2
	if _, err := trip.Fold([]events.Envelope{e1, e2}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with repeated RideRequested: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldRejectsAggregateIDMismatch(t *testing.T) {
	e1 := trip.Request("trip-1", sampleRequest(), time.Now())
	tr := mustFold(t, []events.Envelope{e1})
	e2, err := tr.Assign("driver-1", driver, 300, time.Now())
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	e2.AggregateID = "trip-2"
	if _, err := trip.Fold([]events.Envelope{e1, e2}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with aggregate id mismatch: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldRejectsEventInvalidForState(t *testing.T) {
	e1 := trip.Request("trip-1", sampleRequest(), time.Now())
	// TripStarted requires DriverArrived, not Requested.
	e2, err := events.New("trip-1", 2, events.TripStarted, struct{}{}, time.Now())
	if err != nil {
		t.Fatalf("events.New: %v", err)
	}
	if _, err := trip.Fold([]events.Envelope{e1, e2}); !errors.Is(err, trip.ErrCorruptStream) {
		t.Errorf("Fold with event invalid for state: err = %v, want ErrCorruptStream", err)
	}
}

func TestFoldReconstructsStateIncrementally(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	reqEvent := trip.Request("trip-1", sampleRequest(), now)
	reqTrip := mustFold(t, []events.Envelope{reqEvent})

	assignEvent, err := reqTrip.Assign("driver-1", driver, 300, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	assignedTrip := mustFold(t, []events.Envelope{reqEvent, assignEvent})

	arriveEvent, err := assignedTrip.Arrive(now.Add(2 * time.Minute))
	if err != nil {
		t.Fatalf("Arrive: %v", err)
	}
	arrivedTrip := mustFold(t, []events.Envelope{reqEvent, assignEvent, arriveEvent})

	startEvent, err := arrivedTrip.Start(now.Add(3 * time.Minute))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	startedTrip := mustFold(t, []events.Envelope{reqEvent, assignEvent, arriveEvent, startEvent})

	completeEvent, err := startedTrip.Complete(5000, 600, now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	completedTrip := mustFold(t, []events.Envelope{reqEvent, assignEvent, arriveEvent, startEvent, completeEvent})

	cancelEvent, err := arrivedTrip.Cancel("rider", arrivedTrip.RiderID, now.Add(4*time.Minute))
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	cancelledTrip := mustFold(t, []events.Envelope{reqEvent, assignEvent, arriveEvent, cancelEvent})

	noDriverEvent, err := reqTrip.NoDriver(now.Add(time.Minute))
	if err != nil {
		t.Fatalf("NoDriver: %v", err)
	}
	noDriverTrip := mustFold(t, []events.Envelope{reqEvent, noDriverEvent})

	tests := []struct {
		name                                                        string
		tr                                                          trip.Trip
		wantDriver                                                  bool
		wantRequestedAt, wantAssignedAt, wantStartedAt, wantEndedAt bool
	}{
		{"RideRequested", reqTrip, false, true, false, false, false},
		{"DriverAssigned", assignedTrip, true, true, true, false, false},
		{"DriverArrived", arrivedTrip, true, true, true, false, false},
		{"TripStarted", startedTrip, true, true, true, true, false},
		{"TripCompleted", completedTrip, true, true, true, true, true},
		{"RideCancelled", cancelledTrip, true, true, true, false, true},
		{"NoDriverFound", noDriverTrip, false, true, false, false, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.wantDriver {
				if tc.tr.Driver == nil || tc.tr.DriverID != "driver-1" || tc.tr.EtaSeconds != 300 {
					t.Errorf("Driver/DriverID/EtaSeconds = %+v/%q/%d, want set to driver-1/300", tc.tr.Driver, tc.tr.DriverID, tc.tr.EtaSeconds)
				}
			} else if tc.tr.Driver != nil || tc.tr.DriverID != "" {
				t.Errorf("Driver/DriverID = %+v/%q, want unset", tc.tr.Driver, tc.tr.DriverID)
			}

			if got, want := tc.tr.RequestedAt != nil, tc.wantRequestedAt; got != want {
				t.Errorf("RequestedAt set = %v, want %v", got, want)
			}
			if got, want := tc.tr.AssignedAt != nil, tc.wantAssignedAt; got != want {
				t.Errorf("AssignedAt set = %v, want %v", got, want)
			}
			if got, want := tc.tr.StartedAt != nil, tc.wantStartedAt; got != want {
				t.Errorf("StartedAt set = %v, want %v", got, want)
			}
			if got, want := tc.tr.EndedAt != nil, tc.wantEndedAt; got != want {
				t.Errorf("EndedAt set = %v, want %v", got, want)
			}
		})
	}
}

func TestDecisionsDoNotMutateReceiver(t *testing.T) {
	tr := tripInState(t, trip.Requested)
	before := tr

	if _, err := tr.Assign("driver-1", driver, 300, time.Now()); err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if !reflect.DeepEqual(tr, before) {
		t.Errorf("Trip mutated by Assign: got %+v, want %+v", tr, before)
	}
}
