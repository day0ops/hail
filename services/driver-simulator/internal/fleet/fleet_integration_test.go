//go:build integration

package fleet

import (
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/testutil"
)

// nearDrop is ~40 m from origin, so the trip leg clamps to 4 m/s and takes
// about 10 ticks; the pickup is origin itself.
var nearDrop = events.Place{Lat: origin.Lat + 0.00036, Lng: origin.Lng}

// storeCommands stands in for trip-service: each command appends the
// matching event to RIDES.
type storeCommands struct {
	store *natsx.Store
	mu    sync.Mutex
	sent  []string
}

func (c *storeCommands) Send(ctx context.Context, tripID, cmd string, _ any) (int, error) {
	typ := map[string]string{cmdArrive: events.DriverArrived, cmdStart: events.TripStarted, cmdComplete: events.TripCompleted}[cmd]
	subject := natsx.TripSubject(tripID)
	evs, last, err := c.store.Load(context.Background(), subject)
	if err != nil {
		return 0, err
	}
	var data any = struct{}{}
	if cmd == cmdComplete {
		data = events.TripCompletedData{}
	}
	e, err := events.New(tripID, uint64(len(evs)+1), typ, data, time.Now())
	if err != nil {
		return 0, err
	}
	if _, err := c.store.Append(ctx, subject, last, e); err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.sent = append(c.sent, tripID+" "+cmd)
	c.mu.Unlock()
	return http.StatusOK, nil
}

func (c *storeCommands) commands() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.sent...)
}

func appendEvent(t *testing.T, store *natsx.Store, tripID string, version uint64, typ string, data any) {
	t.Helper()
	e, err := events.New(tripID, version, typ, data, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, last, err := store.Load(context.Background(), natsx.TripSubject(tripID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(context.Background(), natsx.TripSubject(tripID), last, e); err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
}

// TestRebuildResumesTrip seeds RideRequested and DriverAssigned, starts a
// fresh fleet, and expects it to resume and complete the trip. A second
// trip assigned after startup arrives through the live subscription.
func TestRebuildResumesTrip(t *testing.T) {
	url := testutil.StartNATS(t)
	nc, js, err := natsx.Connect(url, "fleet-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	ctx := context.Background()
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatal(err)
	}
	kvBucket, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	store := &natsx.Store{JS: js}

	appendEvent(t, store, "trip-resume", 1, events.RideRequested, events.RideRequestedData{Pickup: origin, Dropoff: nearDrop})
	appendEvent(t, store, "trip-resume", 2, events.DriverAssigned, events.DriverAssignedData{DriverID: DriverID(0)})

	// Park both drivers near the pickup so the legs finish quickly.
	positions := NATSPositions{KV: kvBucket}
	for i := range 2 {
		if err := positions.Put(ctx, DriverID(i), sim.DriverPosition{Lat: origin.Lat, Lng: origin.Lng, Status: sim.StatusIdle}); err != nil {
			t.Fatal(err)
		}
	}

	cmds := &storeCommands{store: store}
	f := New(Config{
		Router: &fakeRouter{}, Commands: cmds,
		Positions: positions, Stream: NATSStream{JS: js},
		Rand:        rand.New(rand.NewSource(1)),
		InitialSize: 2, MinIdle: 0, MaxSize: 150,
	})
	runCtx, cancel := context.WithCancel(ctx)
	runErr := make(chan error, 1)
	go func() { runErr <- f.Run(runCtx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-runErr; err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	// Live path: assigned once the fleet is running and publishing.
	waitFor(t, 30*time.Second, "a published position", func() bool {
		entry, err := kvBucket.Get(ctx, DriverID(1))
		if err != nil {
			return false
		}
		var p sim.DriverPosition
		return json.Unmarshal(entry.Value(), &p) == nil && !p.UpdatedAt.IsZero()
	})
	appendEvent(t, store, "trip-live", 1, events.RideRequested, events.RideRequestedData{Pickup: origin, Dropoff: nearDrop})
	appendEvent(t, store, "trip-live", 2, events.DriverAssigned, events.DriverAssignedData{DriverID: DriverID(1)})

	waitFor(t, 3*time.Minute, "resumed trip to complete", func() bool {
		evs, _, _ := store.Load(ctx, natsx.TripSubject("trip-resume"))
		return len(evs) > 0 && evs[len(evs)-1].Type == events.TripCompleted
	})

	waitFor(t, 3*time.Minute, "live trip to complete", func() bool {
		evs, _, _ := store.Load(ctx, natsx.TripSubject("trip-live"))
		return len(evs) > 0 && evs[len(evs)-1].Type == events.TripCompleted
	})

	want := []string{"trip-resume arrive", "trip-resume start", "trip-resume complete", "trip-live arrive", "trip-live start", "trip-live complete"}
	got := cmds.commands()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("commands %v missing %q", got, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("commands = %v, want exactly one of each", got)
	}
}

func waitFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
