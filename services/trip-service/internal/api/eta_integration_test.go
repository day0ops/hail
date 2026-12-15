//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/trip-service/internal/api"
)

// TestFleetWatchMirrorsBucket checks that Fleet.Watch picks up a position
// already in the bucket, a live put, and a delete.
func TestFleetWatchMirrorsBucket(t *testing.T) {
	nc, js, err := natsx.Connect(testutil.SharedNATS(t), "trip-service-eta-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	kv, err := js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: "eta_watch_test", History: 1})
	if err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	t.Cleanup(func() { _ = js.DeleteKeyValue(context.Background(), "eta_watch_test") })

	put := func(id string, p sim.DriverPosition) {
		t.Helper()
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(ctx, id, b); err != nil {
			t.Fatalf("put %s: %v", id, err)
		}
	}
	fleet := api.NewFleet()
	etaIs := func(want int, present bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			got, ok := fleet.PickupETA(etaPickup, time.Now())
			if ok == present && (!present || got == want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("PickupETA = %d, %v; want %d, %v", got, ok, want, present)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	far, near := north(2400), north(900)
	put("drv-far", position(far, sim.StatusIdle, time.Now()))
	go func() { _ = fleet.Watch(ctx, kv) }()
	etaIs(wantETA(geo.HaversineMeters(etaPickup, far)), true)

	put("drv-near", position(near, sim.StatusIdle, time.Now()))
	etaIs(wantETA(geo.HaversineMeters(etaPickup, near)), true)

	if err := kv.Delete(ctx, "drv-near"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := kv.Delete(ctx, "drv-far"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	etaIs(0, false)
}
