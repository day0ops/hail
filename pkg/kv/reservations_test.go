//go:build integration

package kv_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithSharedNATS(m))
}

// newTestReservations opens a single-key-history KV bucket on the shared
// NATS container, standing in for driver_assignments/active_rides. Tests
// keep to their own keys.
func newTestReservations(t *testing.T) *kv.Reservations {
	t.Helper()

	url := testutil.SharedNATS(t)
	nc, js, err := natsx.Connect(url, "kv-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	bucket, err := js.CreateKeyValue(context.Background(), jetstream.KeyValueConfig{
		Bucket: "test_reservations",
		TTL:    10 * time.Minute,
	})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	return &kv.Reservations{KV: bucket}
}

func TestReserve(t *testing.T) {
	r := newTestReservations(t)
	ctx := context.Background()

	if err := r.Reserve(ctx, "driver-1", "t1"); err != nil {
		t.Fatalf("reserve t1: %v", err)
	}

	// A second reservation of the same key by another trip must fail,
	// naming the current holder.
	err := r.Reserve(ctx, "driver-1", "t2")
	var held *kv.HeldError
	if !errors.As(err, &held) {
		t.Fatalf("want *HeldError, got %v", err)
	}
	if held.Holder != "t1" {
		t.Fatalf("want holder t1, got %s", held.Holder)
	}

	// The same trip reserving again is idempotent.
	if err := r.Reserve(ctx, "driver-1", "t1"); err != nil {
		t.Fatalf("re-reserve t1: %v", err)
	}

	// Release by the wrong trip is a no-op.
	if err := r.Release(ctx, "driver-1", "t2"); err != nil {
		t.Fatalf("release by wrong trip: %v", err)
	}
	if err := r.Reserve(ctx, "driver-1", "t2"); !errors.As(err, &held) || held.Holder != "t1" {
		t.Fatalf("key released by wrong trip, holder now: %v", err)
	}

	// Takeover from the current holder succeeds.
	if err := r.Takeover(ctx, "driver-1", "t1", "t2"); err != nil {
		t.Fatalf("takeover t1->t2: %v", err)
	}
	if err := r.Reserve(ctx, "driver-1", "t2"); err != nil {
		t.Fatalf("reserve after takeover should be a no-op for t2: %v", err)
	}

	// A stale takeover (the key no longer holds fromTripID) fails.
	err = r.Takeover(ctx, "driver-1", "t1", "t3")
	if !errors.As(err, &held) {
		t.Fatalf("want *HeldError for stale takeover, got %v", err)
	}
	if held.Holder != "t2" {
		t.Fatalf("want holder t2, got %s", held.Holder)
	}

	// Release by the actual holder removes the reservation, and a
	// different trip can then reserve the same key over the delete marker.
	if err := r.Release(ctx, "driver-1", "t2"); err != nil {
		t.Fatalf("release by holder: %v", err)
	}
	if err := r.Reserve(ctx, "driver-1", "t4"); err != nil {
		t.Fatalf("reserve over released key: %v", err)
	}
}

func TestReserveConcurrentExactlyOneWins(t *testing.T) {
	r := newTestReservations(t)
	ctx := context.Background()

	const n = 20
	var wg sync.WaitGroup
	results := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = r.Reserve(ctx, "driver-race", tripName(i))
		}(i)
	}
	wg.Wait()

	wins := 0
	for _, err := range results {
		if err == nil {
			wins++
			continue
		}
		var held *kv.HeldError
		if !errors.As(err, &held) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("want exactly 1 winner, got %d", wins)
	}
}

func tripName(i int) string {
	return "trip-" + string(rune('a'+i))
}
