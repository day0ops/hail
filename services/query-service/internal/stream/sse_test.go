package stream_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/query-service/internal/projection"
	"github.com/day0ops/hail/services/query-service/internal/stream"
)

// fakeSource feeds the handler a fixed snapshot and a controllable change
// channel.
type fakeSource struct {
	rider    projection.RiderView
	ops      projection.OpsView
	ch       chan projection.Change
	canceled chan struct{}
}

func newFake() *fakeSource {
	return &fakeSource{ch: make(chan projection.Change, 16), canceled: make(chan struct{})}
}

func (f *fakeSource) sub() (<-chan projection.Change, func()) {
	var once sync.Once
	return f.ch, func() { once.Do(func() { close(f.canceled) }) }
}

func (f *fakeSource) SubscribeRider(string) (projection.RiderView, <-chan projection.Change, func()) {
	ch, cancel := f.sub()
	return f.rider, ch, cancel
}

func (f *fakeSource) SubscribeOps() (projection.OpsView, <-chan projection.Change, func()) {
	ch, cancel := f.sub()
	return f.ops, ch, cancel
}

func (f *fakeSource) RiderView(string) projection.RiderView { return f.rider }
func (f *fakeSource) OpsView() projection.OpsView           { return f.ops }

type sseEvent struct{ name, data string }

// reader parses an SSE body into events; comments arrive as name ":".
type reader struct{ s *bufio.Scanner }

func newReader(body *bufio.Scanner) *reader { return &reader{body} }

func (r *reader) next(t *testing.T) sseEvent {
	t.Helper()
	var ev sseEvent
	for r.s.Scan() {
		line := r.s.Text()
		switch {
		case line == "":
			if ev.name != "" {
				return ev
			}
		case strings.HasPrefix(line, ": "):
			return sseEvent{name: ":", data: line[2:]}
		case strings.HasPrefix(line, "event: "):
			ev.name = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			ev.data = line[len("data: "):]
		}
	}
	t.Fatalf("stream ended: %v", r.s.Err())
	return ev
}

func open(t *testing.T, src stream.Source, hb time.Duration, path string, hdr http.Header) (*http.Response, *reader, context.CancelFunc) {
	t.Helper()
	srv := httptest.NewServer(stream.Handler(src, hb))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp, newReader(bufio.NewScanner(resp.Body)), cancel
}

func riderHdr(id string) http.Header { return http.Header{"X-Rider-Id": {id}} }

func tripChange(id, rider string, state api.TripState) projection.Change {
	return projection.Change{Trip: &projection.TripView{ID: id, RiderID: rider, State: state}}
}

func TestRiderStreamSnapshotFirstThenDeltas(t *testing.T) {
	f := newFake()
	f.rider = projection.RiderView{Trip: &projection.TripView{ID: "t1", RiderID: "r1", State: "Requested"}}
	resp, r, _ := open(t, f, time.Hour, "/me/stream", riderHdr("r1"))

	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
	if resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Errorf("headers = %v", resp.Header)
	}

	snap := r.next(t)
	if snap.name != "snapshot" {
		t.Fatalf("first event = %q, want snapshot", snap.name)
	}
	var rv projection.RiderView
	if err := json.Unmarshal([]byte(snap.data), &rv); err != nil || rv.Trip == nil || rv.Trip.ID != "t1" {
		t.Fatalf("snapshot = %s (%v)", snap.data, err)
	}

	f.ch <- tripChange("t1", "r1", "DriverAssigned")
	ev := r.next(t)
	if ev.name != "trip" || !strings.Contains(ev.data, `"id":"t1"`) || !strings.Contains(ev.data, "DriverAssigned") {
		t.Fatalf("event = %+v, want trip delta", ev)
	}

	f.ch <- projection.Change{DriverID: "d1", Position: &sim.DriverPosition{Lat: 7}}
	ev = r.next(t)
	if ev.name != "position" || !strings.Contains(ev.data, `"driverId":"d1"`) || !strings.Contains(ev.data, `"lat":7`) {
		t.Fatalf("event = %+v, want d1 position", ev)
	}

	f.ch <- projection.Change{DriverID: "d1", Removed: true}
	ev = r.next(t)
	if ev.name != "position" || !strings.Contains(ev.data, `"removed":true`) || strings.Contains(ev.data, "position") {
		t.Fatalf("removal event = %+v", ev)
	}
}

func TestOpsStreamSendsEverything(t *testing.T) {
	f := newFake()
	f.ops = projection.OpsView{Trips: []projection.TripView{}, Drivers: map[string]sim.DriverPosition{}}
	_, r, _ := open(t, f, time.Hour, "/ops/stream", nil)
	if ev := r.next(t); ev.name != "snapshot" {
		t.Fatalf("first = %+v", ev)
	}
	f.ch <- tripChange("a", "r9", "Requested")
	f.ch <- projection.Change{DriverID: "d5", Position: &sim.DriverPosition{}}
	if ev := r.next(t); ev.name != "trip" {
		t.Fatalf("got %+v", ev)
	}
	if ev := r.next(t); ev.name != "position" {
		t.Fatalf("got %+v", ev)
	}
}

func TestHeartbeat(t *testing.T) {
	f := newFake()
	_, r, _ := open(t, f, 10*time.Millisecond, "/ops/stream", nil)
	r.next(t) // snapshot
	if ev := r.next(t); ev.name != ":" || ev.data != "hb" {
		t.Fatalf("got %+v, want heartbeat comment", ev)
	}
}

func TestStreamEndsWhenSubscriberDropped(t *testing.T) {
	f := newFake()
	_, r, _ := open(t, f, time.Hour, "/ops/stream", nil)
	r.next(t)
	close(f.ch)
	if r.s.Scan() {
		t.Fatalf("unexpected data after drop: %q", r.s.Text())
	}
}

func TestClientDisconnectCancelsSubscription(t *testing.T) {
	f := newFake()
	_, r, cancel := open(t, f, time.Hour, "/ops/stream", nil)
	r.next(t)
	cancel()
	select {
	case <-f.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("subscription not canceled after disconnect")
	}
}

func TestRiderEndpointsRequireIdentity(t *testing.T) {
	f := newFake()
	for _, path := range []string{"/me/stream", "/me/trip"} {
		rec := httptest.NewRecorder()
		stream.Handler(f, time.Hour).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s status = %d, want 401", path, rec.Code)
		}
		var e httpx.ErrorBody
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "unauthenticated" {
			t.Errorf("%s body = %q, want unauthenticated", path, rec.Body.String())
		}
	}
}

// TestWrongMethodIsJSON405 checks that the read-only endpoints answer a
// non-GET request with the shared JSON 405 and an Allow header.
func TestWrongMethodIsJSON405(t *testing.T) {
	h := stream.Handler(newFake(), time.Hour)
	for _, path := range []string{"/me/stream", "/me/trip", "/ops/stream", "/ops/snapshot"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
			t.Errorf("%s: status = %d, Allow = %q, want 405 and GET", path, rec.Code, rec.Header().Get("Allow"))
		}
		var e httpx.ErrorBody
		if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Error.Code != "method_not_allowed" {
			t.Errorf("%s: body = %q, want method_not_allowed", path, rec.Body.String())
		}
	}
}

func TestSnapshotEndpoints(t *testing.T) {
	f := newFake()
	f.rider = projection.RiderView{Trip: &projection.TripView{ID: "t1", RiderID: "r1"}}
	f.ops = projection.OpsView{Trips: []projection.TripView{{ID: "t1"}}, Drivers: map[string]sim.DriverPosition{}}
	h := stream.Handler(f, time.Hour)

	req := httptest.NewRequest(http.MethodGet, "/me/trip", nil)
	req.Header.Set("x-rider-id", "r1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id":"t1"`) {
		t.Errorf("/me/trip = %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ops/snapshot", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"trips"`) {
		t.Errorf("/ops/snapshot = %d %s", rec.Code, rec.Body.String())
	}
}

// A late payment event for a rider's older trip must not reach the stream
// once the rider has booked again.
func TestRiderStreamIgnoresOlderTrips(t *testing.T) {
	p := projection.New()
	mk := func(trip string, v uint64, typ string, data any, at time.Time) {
		e, err := events.New(trip, v, typ, data, at)
		if err != nil {
			t.Fatal(err)
		}
		p.Apply(e)
	}
	t0 := time.Now()
	mk("t1", 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, t0)
	mk("t1", 2, events.RideCancelled, events.RideCancelledData{}, t0.Add(time.Second))
	mk("t2", 1, events.RideRequested, events.RideRequestedData{RiderID: "r1"}, t0.Add(time.Minute))

	_, r, _ := open(t, p, time.Hour, "/me/stream", riderHdr("r1"))
	if ev := r.next(t); ev.name != "snapshot" || !strings.Contains(ev.data, `"id":"t2"`) {
		t.Fatalf("first = %+v", ev)
	}
	mk("t1", 1, events.PaymentFailed, events.PaymentFailedData{}, t0.Add(2*time.Minute))
	mk("t2", 2, events.RideCancelled, events.RideCancelledData{}, t0.Add(3*time.Minute))
	ev := r.next(t)
	if ev.name != "trip" || !strings.Contains(ev.data, `"id":"t2"`) {
		t.Fatalf("event = %+v, want t2 only (t1 delta leaked)", ev)
	}
}
