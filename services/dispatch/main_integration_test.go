//go:build integration

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/dispatch/internal/saga"
)

// fakeMatcher stands in for matching: it fails the first failFirst calls
// (simulating matching being down, then recovering), then returns driverID
// for every call after.
type fakeMatcher struct {
	mu        sync.Mutex
	calls     int
	failFirst int
	driverID  string
	eta       int
}

func (f *fakeMatcher) Match(context.Context, string, events.Place, []string) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failFirst {
		return "", 0, errors.New("fakeMatcher: matching unavailable")
	}
	return f.driverID, f.eta, nil
}

// fakeTrips stands in for trip-service: Assign always succeeds, recording
// which driver was assigned to which trip.
type fakeTrips struct {
	mu       sync.Mutex
	assigned map[string]string
}

func (f *fakeTrips) Assign(_ context.Context, tripID, driverID string, _ int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.assigned == nil {
		f.assigned = map[string]string{}
	}
	f.assigned[tripID] = driverID
	return false, nil
}

func (f *fakeTrips) assignedDriver(tripID string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.assigned[tripID]
	return d, ok
}

func (f *fakeTrips) NoDriver(context.Context, string) error { return nil }

// newTestEnv starts a NATS container, provisions RIDES and creates the
// dispatch consumer, returning the pieces a test needs to run its own
// dispatcher against them.
func newTestEnv(t *testing.T) (jetstream.JetStream, jetstream.Consumer, *natsx.Store) {
	t.Helper()

	url := testutil.StartNATS(t)
	nc, js, err := natsx.Connect(url, "dispatch-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	if err := natsx.EnsureInfra(context.Background(), js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}

	cons, err := js.CreateOrUpdateConsumer(context.Background(), natsx.RidesStream, natsx.TripsDurableConfig(dispatchDurable))
	if err != nil {
		t.Fatalf("create consumer: %v", err)
	}

	return js, cons, &natsx.Store{JS: js}
}

// newTestDispatcher wires a dispatcher against js/cons and starts d.run in
// the background, asserting it only ever returns cleanly (a graceful
// shutdown via the context newTestDispatcher cancels on cleanup). Tests that
// expect run to return an error build the dispatcher and call run
// themselves instead (see TestDispatch_ConsumerDeleted_RunReturnsError).
func newTestDispatcher(t *testing.T, matcher *fakeMatcher, trips *fakeTrips) *natsx.Store {
	t.Helper()

	js, cons, store := newTestEnv(t)
	d := &dispatcher{
		saga: &saga.Saga{Matcher: matcher, Trips: trips, Clock: time.Now},
		js:   js,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := d.run(ctx, cons); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	return store
}

func publishRideRequested(t *testing.T, store *natsx.Store, tripID string) {
	t.Helper()
	data := events.RideRequestedData{
		RiderID: "rider-1",
		Pickup:  events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Pickup"},
	}
	e, err := events.New(tripID, 1, events.RideRequested, data, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	if _, err := store.Append(context.Background(), natsx.TripSubject(tripID), 0, e); err != nil {
		t.Fatalf("append RideRequested: %v", err)
	}
}

func waitForAssignment(t *testing.T, trips *fakeTrips, tripID string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if driverID, ok := trips.assignedDriver(tripID); ok {
			return driverID
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("trip %s was never assigned within %s", tripID, timeout)
	return ""
}

func TestDispatch_AssignsRideRequested(t *testing.T) {
	matcher := &fakeMatcher{driverID: "driver-1", eta: 120}
	trips := &fakeTrips{}
	store := newTestDispatcher(t, matcher, trips)

	publishRideRequested(t, store, "trip-assign")

	if got := waitForAssignment(t, trips, "trip-assign", 5*time.Second); got != "driver-1" {
		t.Fatalf("assigned driver = %q, want driver-1", got)
	}
}

// TestDispatch_MatcherErrorThenSuccess_RedeliversAndAssigns checks that a
// matcher failure on the first delivery doesn't sink the trip: JetStream
// redelivers after the backoff, and the second attempt (matching now
// healthy) assigns it.
func TestDispatch_MatcherErrorThenSuccess_RedeliversAndAssigns(t *testing.T) {
	matcher := &fakeMatcher{failFirst: 1, driverID: "driver-2", eta: 90}
	trips := &fakeTrips{}
	store := newTestDispatcher(t, matcher, trips)

	publishRideRequested(t, store, "trip-retry")

	if got := waitForAssignment(t, trips, "trip-retry", 10*time.Second); got != "driver-2" {
		t.Fatalf("assigned driver = %q, want driver-2", got)
	}
}

// TestDispatch_ConsumerDeleted_RunReturnsError checks that run surfaces an
// error (rather than quietly exiting with nil) when the message iterator
// closes on its own: deleting the durable consumer out from under a running
// pull subscription is exactly that. Without this, dispatch would keep
// running with nothing left consuming (the zombie process this guards
// against).
func TestDispatch_ConsumerDeleted_RunReturnsError(t *testing.T) {
	js, cons, _ := newTestEnv(t)
	d := &dispatcher{
		saga: &saga.Saga{Matcher: &fakeMatcher{driverID: "driver-1"}, Trips: &fakeTrips{}, Clock: time.Now},
		js:   js,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		runErr <- d.run(ctx, cons)
	}()

	// Give the pull subscription a moment to actually start before deleting
	// the consumer out from under it.
	time.Sleep(200 * time.Millisecond)
	if err := js.DeleteConsumer(context.Background(), natsx.RidesStream, dispatchDurable); err != nil {
		t.Fatalf("delete consumer: %v", err)
	}

	select {
	case err := <-runErr:
		if err == nil {
			t.Fatal("run returned nil after the consumer was deleted, want a non-nil error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return within 5s of the consumer being deleted")
	}
}
