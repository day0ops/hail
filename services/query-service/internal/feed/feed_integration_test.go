//go:build integration

package feed_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/query-service/internal/feed"
	"github.com/day0ops/hail/services/query-service/internal/projection"
	"github.com/day0ops/hail/services/query-service/internal/stream"
)

const completedTrips = 200 // 5 events each: 1000 events

func appendEvent(t *testing.T, store *natsx.Store, trip string, v uint64, typ string, data any, lastSeq uint64) uint64 {
	t.Helper()
	e, err := events.New(trip, v, typ, data, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	seq, err := store.Append(context.Background(), natsx.TripSubject(trip), lastSeq, e)
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

func seedCompleted(t *testing.T, store *natsx.Store, trip, rider string) {
	t.Helper()
	seq := appendEvent(t, store, trip, 1, events.RideRequested, events.RideRequestedData{RiderID: rider, FareCents: 900, Currency: "USD"}, 0)
	seq = appendEvent(t, store, trip, 2, events.DriverAssigned, events.DriverAssignedData{DriverID: "d1"}, seq)
	seq = appendEvent(t, store, trip, 3, events.DriverArrived, struct{}{}, seq)
	seq = appendEvent(t, store, trip, 4, events.TripStarted, struct{}{}, seq)
	appendEvent(t, store, trip, 5, events.TripCompleted, events.TripCompletedData{}, seq)
}

func status(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestCatchUpGatesReadinessAndServesSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	url := testutil.StartNATS(t)
	nc, js, err := natsx.Connect(url, "query-it")
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatal(err)
	}

	store := &natsx.Store{JS: js}
	for i := range completedTrips {
		seedCompleted(t, store, fmt.Sprintf("trip-%d", i), fmt.Sprintf("rider-%d", i))
	}
	positions, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sim.DriverPosition{Lat: 37.7, Lng: -122.4, Status: "idle"})
	if _, err := positions.Put(ctx, "d1", raw); err != nil {
		t.Fatal(err)
	}

	gate := make(chan struct{})
	proj := projection.New()
	f := &feed.Feed{JS: js, KV: positions, Proj: proj, Pod: "query-service-0", StartGate: gate}
	ready := func() bool { return f.Ready() && nc.IsConnected() }
	srv := httptest.NewServer(httpx.NewServer(":0", stream.Handler(proj, time.Hour), ready).Handler)
	defer srv.Close()

	runCtx, stopRun := context.WithCancel(ctx)
	runDone := make(chan error, 1)
	go func() { runDone <- f.Run(runCtx) }()
	defer func() {
		stopRun()
		if err := <-runDone; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()

	if got := status(t, srv.URL+"/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before catch-up = %d, want 503", got)
	}

	close(gate)
	deadline := time.Now().Add(30 * time.Second)
	for status(t, srv.URL+"/readyz") != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("/readyz never became 200")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Ready implies every seeded event is applied.
	if v := proj.RiderView("rider-199"); v.Trip == nil || v.Trip.State != "Completed" || v.Trip.Version != 5 {
		t.Fatalf("rider-199 view after ready = %+v", v.Trip)
	}

	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/me/stream", nil)
	req.Header.Set("x-rider-id", "rider-7")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	var name, data string
	for sc.Scan() && data == "" {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			name = line[len("event: "):]
		} else if strings.HasPrefix(line, "data: ") {
			data = line[len("data: "):]
		}
	}
	var snap projection.RiderView
	if err := json.Unmarshal([]byte(data), &snap); err != nil {
		t.Fatalf("snapshot %q: %v", data, err)
	}
	if name != "snapshot" || snap.Trip == nil || snap.Trip.ID != "trip-7" || snap.Trip.State != "Completed" || snap.Driver != nil {
		t.Fatalf("snapshot = %s %s", name, data)
	}

	// Live tail and KV are followed after catch-up.
	appendEvent(t, store, "trip-live", 1, events.RideRequested, events.RideRequestedData{RiderID: "rider-live"}, 0)
	raw, _ = json.Marshal(sim.DriverPosition{Lat: 1, Status: "idle"})
	if _, err := positions.Put(ctx, "d2", raw); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(30 * time.Second)
	for {
		ops := proj.OpsView()
		if len(ops.Trips) == 1 && len(ops.Drivers) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live tail not applied: %+v", ops)
		}
		time.Sleep(50 * time.Millisecond)
	}

	ops, err := js.Stream(ctx, natsx.OpsStream)
	if err != nil {
		t.Fatal(err)
	}
	// Published just after ready flips, so poll briefly.
	var msg *jetstream.RawStreamMsg
	deadline = time.Now().Add(10 * time.Second)
	for {
		msg, err = ops.GetLastMsgForSubject(ctx, feed.ReplaySubject)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ops.replay not published: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var replay feed.ReplayEvent
	if err := json.Unmarshal(msg.Data, &replay); err != nil || replay.Replayed != 1000 || replay.Total != 1000 || replay.Pod != "query-service-0" {
		t.Fatalf("ops.replay = %s (%v)", msg.Data, err)
	}
}
