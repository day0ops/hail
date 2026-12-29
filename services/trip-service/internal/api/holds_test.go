//go:build integration

package api_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/natsx"
)

// TestSweepHolds checks that a hold outlives any wait while its trip is live,
// so a night with the cluster asleep cannot give a rider a second car, and
// that old holds without a live trip behind them are released.
func TestSweepHolds(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	ctx := t.Context()
	bucket := func(name string) jetstream.KeyValue {
		t.Helper()
		b, err := env.js.KeyValue(ctx, name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		return b
	}
	rides, drivers := bucket(natsx.ActiveRidesBucket), bucket(natsx.DriverAssignmentsBucket)

	env.seedDriver(t, "sweep-driver")
	bookTrip(t, h, "sweep-rider", "sweep-live")
	if rec := assignDriver(t, h, "sweep-live", "sweep-driver"); rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, body = %s", rec.Code, rec.Body.String())
	}
	env.buildCompletedTrip(t, "sweep-done", "sweep-rider-done", "sweep-driver-done")

	// What a crash between a hold and its trip event, or before the release
	// that follows a trip's end, leaves behind.
	stale := []struct {
		bucket      jetstream.KeyValue
		key, holder string
	}{
		{rides, "sweep-rider-done", "sweep-done"},
		{rides, "sweep-rider-crashed", "sweep-never-booked"},
		{drivers, "sweep-driver-done", "sweep-done"},
		{drivers, "sweep-driver-other", "sweep-live"},
	}
	for _, s := range stale {
		if _, err := s.bucket.Put(ctx, s.key, []byte(s.holder)); err != nil {
			t.Fatalf("seed hold on %s: %v", s.key, err)
		}
	}
	holder := func(b jetstream.KeyValue, key string) string {
		t.Helper()
		e, err := b.Get(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			return ""
		}
		if err != nil {
			t.Fatalf("get %s: %v", key, err)
		}
		return string(e.Value())
	}

	if err := env.srv.SweepHolds(ctx); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	for _, s := range stale {
		if got := holder(s.bucket, s.key); got != s.holder {
			t.Errorf("fresh hold on %s is %q after a sweep, want %q: its trip event may be on the way", s.key, got, s.holder)
		}
	}

	env.srv.Now = func() time.Time { return time.Now().Add(14 * time.Hour) }
	if err := env.srv.SweepHolds(ctx); err != nil {
		t.Fatalf("sweep 14 hours later: %v", err)
	}
	for _, s := range stale {
		if got := holder(s.bucket, s.key); got != "" {
			t.Errorf("hold on %s is still %q", s.key, got)
		}
	}
	if got := holder(rides, "sweep-rider"); got != "sweep-live" {
		t.Errorf("rider of a live trip is held by %q, want sweep-live", got)
	}
	if got := holder(drivers, "sweep-driver"); got != "sweep-live" {
		t.Errorf("driver of a live trip is held by %q, want sweep-live", got)
	}
}
