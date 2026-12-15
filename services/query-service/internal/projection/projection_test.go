package projection_test

import (
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/query-service/internal/projection"
)

var t0 = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)

func env(t *testing.T, trip string, v uint64, typ string, data any, at time.Time) events.Envelope {
	t.Helper()
	e, err := events.New(trip, v, typ, data, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func requested(t *testing.T, trip, rider string, at time.Time) events.Envelope {
	return env(t, trip, 1, events.RideRequested, events.RideRequestedData{
		RiderID: rider, RiderTier: "standard", FareCents: 1500, Currency: "USD", PricingVersion: "v1",
	}, at)
}

func assigned(t *testing.T, trip, driver string) events.Envelope {
	return env(t, trip, 2, events.DriverAssigned, events.DriverAssignedData{
		DriverID: driver, Driver: events.DriverProfile{Name: "Alex"}, EtaSeconds: 90,
	}, t0.Add(time.Second))
}

func lifecycle(t *testing.T, p *projection.Projection, trip, rider, driver string) {
	p.Apply(requested(t, trip, rider, t0))
	p.Apply(assigned(t, trip, driver))
	p.Apply(env(t, trip, 3, events.DriverArrived, struct{}{}, t0.Add(2*time.Second)))
	p.Apply(env(t, trip, 4, events.TripStarted, struct{}{}, t0.Add(3*time.Second)))
	p.Apply(env(t, trip, 5, events.TripCompleted, events.TripCompletedData{}, t0.Add(4*time.Second)))
}

func tripOf(t *testing.T, p *projection.Projection, rider string) projection.TripView {
	t.Helper()
	v := p.RiderView(rider)
	if v.Trip == nil {
		t.Fatalf("rider %s has no trip", rider)
	}
	return *v.Trip
}

func TestLifecycleAndPayment(t *testing.T) {
	p := projection.New()
	lifecycle(t, p, "t1", "r1", "d1")

	got := tripOf(t, p, "r1")
	if got.State != "Completed" || got.Version != 5 || got.PaymentStatus != "pending" {
		t.Fatalf("after TripCompleted: state=%s version=%d payment=%q", got.State, got.Version, got.PaymentStatus)
	}
	if got.DriverID != "d1" || got.Driver == nil || got.EtaSeconds != 90 || got.AssignedAt == nil || got.StartedAt == nil || got.EndedAt == nil || got.RequestedAt == nil {
		t.Fatalf("trip fields not folded: %+v", got)
	}

	p.Apply(env(t, "t1", 1, events.PaymentCaptured, events.PaymentCapturedData{}, t0.Add(5*time.Second)))
	got = tripOf(t, p, "r1")
	if got.PaymentStatus != "captured" || got.Version != 5 {
		t.Fatalf("after PaymentCaptured: payment=%q version=%d", got.PaymentStatus, got.Version)
	}

	p.Apply(env(t, "t1", 2, events.PaymentFailed, events.PaymentFailedData{}, t0.Add(6*time.Second)))
	if got := tripOf(t, p, "r1"); got.PaymentStatus != "failed" {
		t.Fatalf("after PaymentFailed: payment=%q", got.PaymentStatus)
	}
}

func TestCancelAndNoDriver(t *testing.T) {
	p := projection.New()
	p.Apply(requested(t, "t1", "r1", t0))
	p.Apply(env(t, "t1", 2, events.RideCancelled, events.RideCancelledData{By: "rider"}, t0.Add(time.Second)))
	if got := tripOf(t, p, "r1"); got.State != "Cancelled" || got.EndedAt == nil {
		t.Fatalf("cancel: %+v", got)
	}
	p.Apply(requested(t, "t2", "r2", t0))
	p.Apply(env(t, "t2", 2, events.NoDriverFound, events.NoDriverFoundData{}, t0.Add(time.Second)))
	if got := tripOf(t, p, "r2"); got.State != "NoDriverFound" {
		t.Fatalf("no driver: %+v", got)
	}
}

func TestOrphansSkipped(t *testing.T) {
	p := projection.New()
	p.Apply(env(t, "ghost", 3, events.DriverArrived, struct{}{}, t0))
	p.Apply(env(t, "ghost", 1, events.PaymentCaptured, events.PaymentCapturedData{}, t0))
	if v := p.OpsView(); len(v.Trips) != 0 {
		t.Fatalf("orphans created trips: %+v", v.Trips)
	}
}

func TestRiderViewLatestTripAndPrivacy(t *testing.T) {
	p := projection.New()
	p.SetPosition("d1", sim.DriverPosition{Lat: 1, Lng: 2, Status: "enroute"})
	p.SetPosition("d2", sim.DriverPosition{Lat: 3, Lng: 4, Status: "enroute"})

	p.Apply(requested(t, "t1", "r1", t0))
	if v := p.RiderView("r1"); v.Driver != nil {
		t.Fatalf("driver shown before assignment: %+v", v.Driver)
	}
	p.Apply(assigned(t, "t1", "d1"))
	v := p.RiderView("r1")
	if v.Driver == nil || v.Driver.Lat != 1 {
		t.Fatalf("own driver not shown: %+v", v.Driver)
	}
	if v := p.RiderView("r2"); v.Trip != nil || v.Driver != nil {
		t.Fatalf("other rider sees data: %+v", v)
	}

	// Terminal trip stays visible but exposes no driver position.
	p.Apply(env(t, "t1", 3, events.RideCancelled, events.RideCancelledData{}, t0.Add(time.Second)))
	v = p.RiderView("r1")
	if v.Trip == nil || v.Trip.State != "Cancelled" || v.Driver != nil {
		t.Fatalf("terminal view: %+v", v)
	}

	// A new booking replaces it.
	p.Apply(requested(t, "t2", "r1", t0.Add(time.Minute)))
	if v := p.RiderView("r1"); v.Trip.ID != "t2" {
		t.Fatalf("latest trip = %s, want t2", v.Trip.ID)
	}
}

func TestOpsViewFiltersTerminalAndKeepsDrivers(t *testing.T) {
	p := projection.New()
	lifecycle(t, p, "done", "r1", "d1")
	p.Apply(requested(t, "live", "r2", t0.Add(time.Minute)))
	p.SetPosition("d1", sim.DriverPosition{Lat: 1})
	p.SetPosition("d9", sim.DriverPosition{Lat: 9})

	v := p.OpsView()
	if len(v.Trips) != 1 || v.Trips[0].ID != "live" {
		t.Fatalf("ops trips = %+v", v.Trips)
	}
	if len(v.Drivers) != 2 {
		t.Fatalf("ops drivers = %+v", v.Drivers)
	}
}

func TestKVRemovalEmitsDelta(t *testing.T) {
	p := projection.New()
	p.SetPosition("d1", sim.DriverPosition{Lat: 1})
	ch, cancel := p.Subscribe()
	defer cancel()

	p.RemovePosition("d1")
	if len(p.OpsView().Drivers) != 0 {
		t.Fatal("driver not removed")
	}
	c := <-ch
	if c.DriverID != "d1" || !c.Removed || c.Position != nil || c.Trip != nil {
		t.Fatalf("change = %+v", c)
	}
}

func TestSubscribeSnapshotThenDeltas(t *testing.T) {
	p := projection.New()
	p.Apply(requested(t, "t1", "r1", t0))

	view, ch, cancel := p.SubscribeRider("r1")
	defer cancel()
	if view.Trip == nil || view.Trip.State != "Requested" {
		t.Fatalf("snapshot = %+v", view)
	}
	p.Apply(assigned(t, "t1", "d1"))
	c := <-ch
	if c.Trip == nil || c.Trip.State != "DriverAssigned" {
		t.Fatalf("delta = %+v", c)
	}
	select {
	case extra := <-ch:
		t.Fatalf("unexpected extra change %+v (snapshot state replayed?)", extra)
	default:
	}

	ops, och, ocancel := p.SubscribeOps()
	defer ocancel()
	if len(ops.Trips) != 1 {
		t.Fatalf("ops snapshot = %+v", ops)
	}
	p.SetPosition("d1", sim.DriverPosition{Lat: 5})
	if c := <-och; c.DriverID != "d1" || c.Position == nil || c.Position.Lat != 5 {
		t.Fatalf("position delta = %+v", c)
	}
}

func TestSlowSubscriberDropped(t *testing.T) {
	p := projection.New()
	slow, _ := p.Subscribe()
	fast, cancel := p.Subscribe()
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			p.SetPosition("d1", sim.DriverPosition{Lat: float64(i)})
		}
	}()
	go func() {
		for range fast {
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("projection blocked on slow subscriber")
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-slow:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("slow subscriber channel never closed")
		}
	}
}

func TestCancelIdempotent(t *testing.T) {
	p := projection.New()
	ch, cancel := p.Subscribe()
	cancel()
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("channel not closed after cancel")
	}
}

func TestRiderSubscriptionFiltersAtPublish(t *testing.T) {
	p := projection.New()
	p.Apply(requested(t, "t1", "r1", t0))
	_, ch, cancel := p.SubscribeRider("r1")
	defer cancel()

	p.SetPosition("d1", sim.DriverPosition{Lat: 1}) // not yet assigned
	p.Apply(requested(t, "other", "r2", t0))
	p.Apply(assigned(t, "t1", "d1"))
	p.SetPosition("d1", sim.DriverPosition{Lat: 2})
	p.SetPosition("d9", sim.DriverPosition{Lat: 3})

	c := <-ch
	if c.Trip == nil || c.Trip.ID != "t1" {
		t.Fatalf("first change = %+v, want t1 assignment", c)
	}
	if c := <-ch; c.DriverID != "d1" || c.Position.Lat != 2 {
		t.Fatalf("second change = %+v, want d1 lat 2", c)
	}
	select {
	case c := <-ch:
		t.Fatalf("leaked change %+v", c)
	default:
	}
}

// TestRequestedVersionFromEvent checks that a new trip takes its version from
// the RideRequested envelope rather than assuming 1.
func TestRequestedVersionFromEvent(t *testing.T) {
	p := projection.New()
	p.Apply(env(t, "t1", 3, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, t0))
	if got := tripOf(t, p, "r1"); got.Version != 3 {
		t.Fatalf("version = %d, want 3", got.Version)
	}
}

// TestRiderStopsSeeingDriverAfterTerminal checks that once a rider's trip
// ends, the freed driver's positions no longer reach that rider.
func TestRiderStopsSeeingDriverAfterTerminal(t *testing.T) {
	p := projection.New()
	p.Apply(requested(t, "t1", "r1", t0))
	p.Apply(assigned(t, "t1", "d1"))
	_, ch, cancel := p.SubscribeRider("r1")
	defer cancel()

	p.SetPosition("d1", sim.DriverPosition{Lat: 1})
	p.Apply(env(t, "t1", 3, events.RideCancelled, events.RideCancelledData{By: "rider"}, t0.Add(2*time.Second)))
	p.SetPosition("d1", sim.DriverPosition{Lat: 2})

	if c := <-ch; c.DriverID != "d1" || c.Position.Lat != 1 {
		t.Fatalf("first change = %+v, want d1 lat 1 while live", c)
	}
	if c := <-ch; c.Trip == nil || c.Trip.State != api.TripCancelled {
		t.Fatalf("second change = %+v, want the cancellation", c)
	}
	select {
	case c := <-ch:
		t.Fatalf("leaked change %+v after the trip ended", c)
	default:
	}
}

// TestTripViewCarriesGuest checks that RideRequested's guest flag reaches the
// view, and that an older event without the field reads as a non-guest.
func TestTripViewCarriesGuest(t *testing.T) {
	p := projection.New()
	p.Apply(env(t, "t1", 1, events.RideRequested, events.RideRequestedData{
		RiderID: "r1", RiderTier: "standard", Guest: true, FareCents: 1500, Currency: "USD", PricingVersion: "v1",
	}, t0))
	if got := tripOf(t, p, "r1"); !got.Guest {
		t.Errorf("guest trip: Guest = false, want true")
	}

	legacy := events.Envelope{
		ID: "e2", Type: events.RideRequested, AggregateID: "t2", Version: 1, OccurredAt: t0,
		Data: []byte(`{"riderId":"r2","riderTier":"standard","fareCents":1500,"currency":"USD","pricingVersion":"v1"}`),
	}
	p.Apply(legacy)
	if got := tripOf(t, p, "r2"); got.Guest {
		t.Errorf("legacy trip: Guest = true, want false")
	}
}
