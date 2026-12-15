//go:build integration

package projection_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/history-service/internal/projection"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

var (
	requested = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	started   = requested.Add(5 * time.Minute)
	ended     = requested.Add(25 * time.Minute)
)

// harness runs a Projector against fresh NATS and Postgres containers.
type harness struct {
	js    jetstream.JetStream
	cons  jetstream.Consumer
	store *store.Store
	pool  *pgxpool.Pool
}

func start(t *testing.T) *harness {
	t.Helper()
	ctx := context.Background()

	pool, err := store.NewPool(ctx, testutil.StartPostgres(t), "UTC")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	nc, js, err := natsx.Connect(testutil.StartNATS(t), "history-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatal(err)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, natsx.RidesStream, projection.ConsumerConfig())
	if err != nil {
		t.Fatal(err)
	}

	st := &store.Store{Pool: pool}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- (&projection.Projector{Store: st}).Run(runCtx, cons) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return &harness{js: js, cons: cons, store: st, pool: pool}
}

// publish appends env without a Nats-Msg-Id, so a repeat is stored again
// and delivered again, like a redelivery.
func (h *harness) publish(t *testing.T, subject string, env events.Envelope) {
	t.Helper()
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.js.Publish(context.Background(), subject, data); err != nil {
		t.Fatal(err)
	}
}

// drain waits until every published message has been handled and acked.
func (h *harness) drain(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		info, err := h.cons.Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if info.NumPending == 0 && info.NumAckPending == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("consumer not drained: pending %d, ack pending %d", info.NumPending, info.NumAckPending)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (h *harness) count(t *testing.T, tripID string) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM rides WHERE trip_id = $1", tripID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (h *harness) get(t *testing.T, tripID string) store.Ride {
	t.Helper()
	r, err := h.store.Get(context.Background(), "rider-1", tripID)
	if err != nil {
		t.Fatalf("Get %s: %v", tripID, err)
	}
	return r
}

func envelope(t *testing.T, trip string, v uint64, typ string, data any, at time.Time) events.Envelope {
	t.Helper()
	e, err := events.New(trip, v, typ, data, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func tripSummary(withDriver bool) events.TripSummary {
	s := events.TripSummary{
		RiderID:        "rider-1",
		RiderTier:      "standard",
		Guest:          true,
		Pickup:         events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Ferry Building"},
		Dropoff:        events.Place{Lat: 37.8024, Lng: -122.4058, Label: "Coit Tower"},
		FareCents:      1840,
		Currency:       "USD",
		PricingVersion: "v2",
		RequestedAt:    &requested,
		EndedAt:        &ended,
		DistanceMeters: 4200,
	}
	if withDriver {
		s.DriverID = "d1"
		s.Driver = &events.DriverProfile{Name: "Ada", Rating: 4.9, Car: "Prius", Color: "Blue", Plate: "7ABC123"}
		s.StartedAt = &started
	}
	return s
}

func completed(t *testing.T, trip string) events.Envelope {
	return envelope(t, trip, 5, events.TripCompleted, events.TripCompletedData{
		Summary:         tripSummary(true),
		DistanceMeters:  4200,
		DurationSeconds: 1200,
	}, ended)
}

func captured(t *testing.T, trip string) events.Envelope {
	return envelope(t, trip, 1, events.PaymentCaptured, events.PaymentCapturedData{
		AmountCents: 1840, Currency: "USD", ProviderRef: "ch_123",
	}, ended.Add(time.Second))
}

func completedRide(trip, payment, ref string) store.Ride {
	return store.Ride{
		TripID:          trip,
		RiderID:         "rider-1",
		Guest:           true,
		Status:          store.StatusCompleted,
		Pickup:          events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Ferry Building"},
		Dropoff:         events.Place{Lat: 37.8024, Lng: -122.4058, Label: "Coit Tower"},
		RequestedAt:     requested,
		StartedAt:       &started,
		EndedAt:         ended,
		DurationSeconds: 1200,
		DistanceMeters:  4200,
		FareCents:       1840,
		Currency:        "USD",
		PricingVersion:  "v2",
		Driver:          &store.Driver{Name: "Ada", Car: "Prius", Color: "Blue", Plate: "7ABC123"},
		PaymentStatus:   payment,
		ProviderRef:     ref,
	}
}

func assertRide(t *testing.T, got, want store.Ride) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Fatalf("ride\n got %s\nwant %s", g, w)
	}
}

func TestCompletedTripInsertsRow(t *testing.T) {
	h := start(t)
	h.publish(t, natsx.TripSubject("trip-1"), completed(t, "trip-1"))
	h.drain(t)

	assertRide(t, h.get(t, "trip-1"), completedRide("trip-1", store.PaymentPending, ""))
}

func TestCancelledAndNoDriverRows(t *testing.T) {
	h := start(t)

	cancelled := tripSummary(true)
	cancelled.StartedAt = nil
	h.publish(t, natsx.TripSubject("trip-c"), envelope(t, "trip-c", 3, events.RideCancelled, events.RideCancelledData{Summary: cancelled, By: "rider"}, ended))
	h.publish(t, natsx.TripSubject("trip-n"), envelope(t, "trip-n", 2, events.NoDriverFound, events.NoDriverFoundData{Summary: tripSummary(false)}, ended))
	h.drain(t)

	want := completedRide("trip-c", store.PaymentNone, "")
	want.Status = store.StatusCancelled
	want.StartedAt = nil
	want.DurationSeconds = int64(ended.Sub(requested).Seconds())
	assertRide(t, h.get(t, "trip-c"), want)

	want.TripID = "trip-n"
	want.Status = store.StatusNoDriver
	want.Driver = nil
	assertRide(t, h.get(t, "trip-n"), want)

	var nullDrivers bool
	if err := h.pool.QueryRow(context.Background(),
		`SELECT driver_name IS NULL AND driver_car IS NULL AND driver_color IS NULL AND driver_plate IS NULL
		   AND started_at IS NULL AND provider_ref IS NULL
		   FROM rides WHERE trip_id = 'trip-n'`).Scan(&nullDrivers); err != nil {
		t.Fatal(err)
	}
	if !nullDrivers {
		t.Fatal("no-driver row has non-null driver, started_at or provider_ref columns")
	}
}

func TestPaymentBeforeTerminalMerges(t *testing.T) {
	h := start(t)

	h.publish(t, natsx.PaymentSubject("trip-1"), captured(t, "trip-1"))
	h.drain(t)
	if _, err := h.store.Get(context.Background(), "rider-1", "trip-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("payment-only row visible: err = %v, want ErrNotFound", err)
	}

	h.publish(t, natsx.TripSubject("trip-1"), completed(t, "trip-1"))
	h.drain(t)

	if n := h.count(t, "trip-1"); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	assertRide(t, h.get(t, "trip-1"), completedRide("trip-1", store.PaymentPaid, "ch_123"))
}

func TestPaymentFailedAfterTerminal(t *testing.T) {
	h := start(t)

	h.publish(t, natsx.TripSubject("trip-1"), completed(t, "trip-1"))
	h.publish(t, natsx.PaymentSubject("trip-1"), envelope(t, "trip-1", 1, events.PaymentFailed, events.PaymentFailedData{Reason: "provider_rejected"}, ended))
	h.drain(t)

	assertRide(t, h.get(t, "trip-1"), completedRide("trip-1", store.PaymentFailed, ""))
}

func TestRedeliveryIsIdempotent(t *testing.T) {
	h := start(t)
	terminal := completed(t, "trip-1")
	payment := captured(t, "trip-1")

	h.publish(t, natsx.TripSubject("trip-1"), terminal)
	h.publish(t, natsx.PaymentSubject("trip-1"), payment)
	h.drain(t)
	first := h.get(t, "trip-1")
	assertRide(t, first, completedRide("trip-1", store.PaymentPaid, "ch_123"))

	h.publish(t, natsx.PaymentSubject("trip-1"), payment)
	h.publish(t, natsx.TripSubject("trip-1"), terminal)
	h.drain(t)

	if n := h.count(t, "trip-1"); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
	assertRide(t, h.get(t, "trip-1"), first)
}

func TestNonTerminalEventsIgnored(t *testing.T) {
	h := start(t)
	subject := natsx.TripSubject("trip-1")
	h.publish(t, subject, envelope(t, "trip-1", 1, events.RideRequested, events.RideRequestedData{RiderID: "rider-1", Guest: true}, requested))
	h.publish(t, subject, envelope(t, "trip-1", 2, events.DriverAssigned, events.DriverAssignedData{DriverID: "d1"}, requested))
	h.publish(t, subject, envelope(t, "trip-1", 3, events.DriverArrived, struct{}{}, started))
	h.publish(t, subject, envelope(t, "trip-1", 4, events.TripStarted, struct{}{}, started))
	if _, err := h.js.Publish(context.Background(), subject, []byte("not json")); err != nil {
		t.Fatal(err)
	}
	h.drain(t)

	if n := h.count(t, "trip-1"); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}
}

func TestRejectedRowIsAckedAndLaterEventsLand(t *testing.T) {
	h := start(t)

	bad := tripSummary(false)
	bad.Pickup.Label = "a\x00b" // Postgres text rejects NUL: SQLSTATE 22021.
	h.publish(t, natsx.TripSubject("trip-bad"), envelope(t, "trip-bad", 3, events.RideCancelled, events.RideCancelledData{Summary: bad, By: "rider"}, ended))
	h.publish(t, natsx.TripSubject("trip-1"), completed(t, "trip-1"))
	h.drain(t)

	if n := h.count(t, "trip-bad"); n != 0 {
		t.Fatalf("rejected trip rows = %d, want 0", n)
	}
	assertRide(t, h.get(t, "trip-1"), completedRide("trip-1", store.PaymentPending, ""))
}

func TestTransientStoreErrorIsRetried(t *testing.T) {
	h := start(t)
	ctx := context.Background()

	// A missing table (SQLSTATE 42P01) is not a data rejection, so the
	// delivery is nak'd and lands once the table is back.
	if _, err := h.pool.Exec(ctx, "ALTER TABLE rides RENAME TO rides_away"); err != nil {
		t.Fatal(err)
	}
	h.publish(t, natsx.TripSubject("trip-1"), completed(t, "trip-1"))

	deadline := time.Now().Add(30 * time.Second)
	for {
		info, err := h.cons.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if info.NumRedelivered > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("delivery never redelivered: ack pending %d", info.NumAckPending)
		}
		time.Sleep(50 * time.Millisecond)
	}

	if _, err := h.pool.Exec(ctx, "ALTER TABLE rides_away RENAME TO rides"); err != nil {
		t.Fatal(err)
	}
	h.drain(t)
	assertRide(t, h.get(t, "trip-1"), completedRide("trip-1", store.PaymentPending, ""))
}
