package fleet

import (
	"context"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/pkg/sim"
)

var (
	origin  = events.Place{Lat: 37.77, Lng: -122.42}
	pickupP = events.Place{Lat: 37.77 + 0.0045, Lng: -122.42} // ~500 m north
	dropP   = events.Place{Lat: 37.77 + 0.0135, Lng: -122.42} // ~1 km beyond pickup
	t0      = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
)

type fakeRouter struct {
	mu        sync.Mutex
	failFirst int
	calls     int
}

func (r *fakeRouter) Route(_ context.Context, from, to events.Place) (osrm.Route, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.calls <= r.failFirst {
		return osrm.Route{}, osrm.ErrUnavailable
	}
	return osrm.Route{Points: []events.Place{from, to}, DistanceM: geo.HaversineMeters(from, to)}, nil
}

func (r *fakeRouter) Nearest(_ context.Context, p events.Place) (events.Place, string, error) {
	return p, "", nil
}

type cmdCall struct {
	trip, cmd string
	tick      int
	body      any
}

type fakeCommands struct {
	mu      sync.Mutex
	calls   []cmdCall
	tick    int
	respond func(trip, cmd string, n int) int // n counts calls of this trip+cmd
}

func (c *fakeCommands) Send(_ context.Context, trip, cmd string, body any) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, cmdCall{trip, cmd, c.tick, body})
	return c.respond(trip, cmd, c.count(trip, cmd)), nil
}

func (c *fakeCommands) count(trip, cmd string) int {
	n := 0
	for _, x := range c.calls {
		if x.trip == trip && x.cmd == cmd {
			n++
		}
	}
	return n
}

func (c *fakeCommands) countOf(trip, cmd string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count(trip, cmd)
}

// countCmd counts sends of cmd across every trip.
func (c *fakeCommands) countCmd(cmd string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, x := range c.calls {
		if x.cmd == cmd {
			n++
		}
	}
	return n
}

func (c *fakeCommands) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func (c *fakeCommands) tickOf(trip, cmd string, nth int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := 0
	for _, x := range c.calls {
		if x.trip == trip && x.cmd == cmd {
			if i++; i == nth {
				return x.tick
			}
		}
	}
	return -1
}

type fakePositions struct {
	mu   sync.Mutex
	m    map[string]sim.DriverPosition
	puts map[string]int
	hist map[string][]sim.DriverPosition
}

func (p *fakePositions) Put(_ context.Context, id string, pos sim.DriverPosition) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.m[id] = pos
	p.puts[id]++
	p.hist[id] = append(p.hist[id], pos)
	return nil
}

func (p *fakePositions) Load(context.Context) (map[string]sim.DriverPosition, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]sim.DriverPosition{}
	for k, v := range p.m {
		out[k] = v
	}
	return out, nil
}

func (p *fakePositions) last(id string) sim.DriverPosition {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.m[id]
}

func (p *fakePositions) putCount(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.puts[id]
}

func (p *fakePositions) history(id string) []sim.DriverPosition {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]sim.DriverPosition(nil), p.hist[id]...)
}

type fakeStream struct {
	mu    sync.Mutex
	trips map[string][]events.Envelope
	order []string
	loads int
}

func (s *fakeStream) add(trip, typ string, data any) { s.addAt(trip, typ, data, t0) }

func (s *fakeStream) addAt(trip, typ string, data any, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.trips[trip]; !ok {
		s.order = append(s.order, trip)
	}
	e, err := events.New(trip, uint64(len(s.trips[trip])+1), typ, data, at)
	if err != nil {
		panic(err)
	}
	s.trips[trip] = append(s.trips[trip], e)
}

func (s *fakeStream) seedAssigned(trip, driver string) {
	s.seedAssignedTo(trip, driver, pickupP, dropP)
}

// seedAssignedTo is seedAssigned with a custom pickup and dropoff, for a
// test that needs a trip leg distance other than pickupP to dropP.
func (s *fakeStream) seedAssignedTo(trip, driver string, pickup, dropoff events.Place) {
	s.add(trip, events.RideRequested, events.RideRequestedData{Pickup: pickup, Dropoff: dropoff})
	s.add(trip, events.DriverAssigned, events.DriverAssignedData{DriverID: driver})
}

func (s *fakeStream) LoadTrip(_ context.Context, trip string) ([]events.Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loads++
	return append([]events.Envelope(nil), s.trips[trip]...), nil
}

func (s *fakeStream) LoadAll(context.Context) ([]events.Envelope, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []events.Envelope
	for _, t := range s.order {
		out = append(out, s.trips[t]...)
	}
	return out, uint64(len(out)), nil
}

func (s *fakeStream) Follow(context.Context, uint64, func(events.Envelope)) error { return nil }

type harness struct {
	t      *testing.T
	f      *Fleet
	router *fakeRouter
	cmds   *fakeCommands
	pos    *fakePositions
	stream *fakeStream
	now    time.Time
	n      int
}

// newHarness builds a fleet of size drivers that keeps minIdle idle, with
// drv-001 parked at origin in the position bucket.
func newHarness(t *testing.T, size, minIdle int) *harness {
	t.Helper()
	h := &harness{
		t:      t,
		router: &fakeRouter{},
		cmds:   &fakeCommands{respond: func(string, string, int) int { return http.StatusOK }},
		pos: &fakePositions{
			m:    map[string]sim.DriverPosition{DriverID(0): {Lat: origin.Lat, Lng: origin.Lng, Status: sim.StatusIdle}},
			puts: map[string]int{}, hist: map[string][]sim.DriverPosition{},
		},
		stream: &fakeStream{trips: map[string][]events.Envelope{}},
		now:    t0,
	}
	h.f = New(Config{
		Router: h.router, Commands: h.cmds, Positions: h.pos, Stream: h.stream,
		Rand:        rand.New(rand.NewSource(1)),
		InitialSize: size, MinIdle: minIdle, MaxSize: 150,
	})
	if err := h.f.Rebuild(context.Background()); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	return h
}

func (h *harness) tick() {
	h.n++
	h.cmds.mu.Lock()
	h.cmds.tick = h.n
	h.cmds.mu.Unlock()
	h.now = h.now.Add(sim.TickInterval)
	h.f.Tick(context.Background(), h.now)
}

func (h *harness) ticks(n int) {
	for range n {
		h.tick()
	}
}

// assign seeds a trip for driver and delivers its DriverAssigned event.
func (h *harness) assign(trip, driver string) {
	h.assignTo(trip, driver, pickupP, dropP)
}

// assignTo is assign with a custom pickup and dropoff.
func (h *harness) assignTo(trip, driver string, pickup, dropoff events.Place) {
	h.stream.seedAssignedTo(trip, driver, pickup, dropoff)
	h.deliver(trip, events.DriverAssigned, events.DriverAssignedData{DriverID: driver})
}

func (h *harness) deliver(trip, typ string, data any) {
	e, err := events.New(trip, 99, typ, data, h.now)
	if err != nil {
		h.t.Fatal(err)
	}
	h.f.OnEvent(e)
}

func TestPacingTargets(t *testing.T) {
	p := newPath([]events.Place{origin, pickupP})
	speed := sim.LegSpeed(p.length(), sim.PickupTarget)
	steps := 0
	for done := false; !done; steps++ {
		_, _, done = p.advance(speed * sim.TickInterval.Seconds())
	}
	if steps < 18 || steps > 22 {
		t.Fatalf("500 m pickup leg took %d ticks, want 20 +/- 2", steps)
	}
}

// TestFirstEnrouteWriteCarriesLegSpeed checks that every moving enroute
// and ontrip position written for an assignment, the first one included,
// carries the leg's paced speed, so readers can size waits from the first
// moving write.
func TestFirstEnrouteWriteCarriesLegSpeed(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.assign("trip-1", DriverID(0))
	h.ticks(150)

	want := map[string]float64{
		sim.StatusEnroute: sim.LegSpeed(geo.HaversineMeters(origin, pickupP), sim.PickupTarget),
		sim.StatusOntrip:  sim.LegSpeed(geo.HaversineMeters(pickupP, dropP), sim.TripTarget),
	}
	moving := map[string]int{}
	for i, p := range h.pos.history(DriverID(0)) {
		if p.TripID != "trip-1" || p.Speed == 0 {
			continue
		}
		moving[p.Status]++
		if p.Speed != want[p.Status] {
			t.Errorf("write %d (%s, moving write %d of the leg) speed = %v, want the leg speed %v", i, p.Status, moving[p.Status], p.Speed, want[p.Status])
		}
	}
	for status := range want {
		if moving[status] == 0 {
			t.Errorf("no moving %s position written for trip-1", status)
		}
	}
}

func TestDriverMovesAtPickupPace(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.assign("trip-1", DriverID(0))
	h.cmds.respond = func(string, string, int) int { return http.StatusServiceUnavailable }
	h.ticks(40)

	moving := 0
	for _, p := range h.pos.history(DriverID(0)) {
		if p.Status == sim.StatusEnroute && p.Speed > 0 {
			moving++
		}
	}
	if moving < 18 || moving > 22 {
		t.Fatalf("driver moved on %d ticks to a 500 m pickup, want 20 +/- 2", moving)
	}
}

func TestLifecycleCommandsInOrder(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.assign("trip-1", DriverID(0))
	h.ticks(150)

	var got []string
	h.cmds.mu.Lock()
	for _, c := range h.cmds.calls {
		got = append(got, c.cmd)
	}
	h.cmds.mu.Unlock()
	want := []string{"arrive", "start", "complete"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("commands = %v, want %v", got, want)
	}
	if d := h.cmds.tickOf("trip-1", "start", 1) - h.cmds.tickOf("trip-1", "arrive", 1); d != 3 {
		t.Fatalf("start sent %d ticks after arrive, want 3", d)
	}
	if d := h.cmds.tickOf("trip-1", "complete", 1) - h.cmds.tickOf("trip-1", "start", 1); d < 55 || d > 70 {
		t.Fatalf("trip leg took %d ticks, want about 60", d)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle || p.TripID != "" {
		t.Fatalf("final position = %+v, want idle with no trip", p)
	}
}

func TestCompleteCarriesTripLegMetrics(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.assign("trip-1", DriverID(0))
	h.ticks(150)

	h.cmds.mu.Lock()
	defer h.cmds.mu.Unlock()
	for _, c := range h.cmds.calls {
		if c.cmd != "complete" {
			if c.body != nil {
				t.Errorf("%s sent body %v, want none", c.cmd, c.body)
			}
			continue
		}
		b, ok := c.body.(api.CompleteRequest)
		if !ok {
			t.Fatalf("complete body = %#v, want api.CompleteRequest", c.body)
		}
		wantDist := int64(geo.HaversineMeters(pickupP, dropP) + 0.5)
		if b.DistanceMeters < wantDist-1 || b.DistanceMeters > wantDist+1 {
			t.Errorf("distanceMeters = %d, want about %d (the trip leg)", b.DistanceMeters, wantDist)
		}
		startTick := h.cmds.calls[indexOf(h.cmds.calls, "start")].tick
		if want := int64(c.tick - startTick); b.DurationSeconds != want || want < 55 {
			t.Errorf("durationSeconds = %d, want %d (start to complete, about 60)", b.DurationSeconds, want)
		}
		return
	}
	t.Fatal("complete never sent")
}

// TestLongTripLegStaysAtCap checks that a trip leg too long for sim.TripTarget
// never publishes a speed above sim.MaxSpeed, and that complete arrives at
// roughly the leg's length over sim.MaxSpeed ticks after start.
func TestLongTripLegStaysAtCap(t *testing.T) {
	h := newHarness(t, 1, 0)
	longDropoff := events.Place{Lat: pickupP.Lat + 0.09, Lng: pickupP.Lng} // ~10 km
	h.assignTo("trip-1", DriverID(0), pickupP, longDropoff)
	h.ticks(600)

	for _, p := range h.pos.history(DriverID(0)) {
		if p.Speed > sim.MaxSpeed {
			t.Fatalf("published speed %v exceeds the %v m/s cap", p.Speed, sim.MaxSpeed)
		}
	}

	startTick := h.cmds.tickOf("trip-1", "start", 1)
	completeTick := h.cmds.tickOf("trip-1", "complete", 1)
	want := int(geo.HaversineMeters(pickupP, longDropoff) / sim.MaxSpeed)
	if got := completeTick - startTick; got < want-2 || got > want+10 {
		t.Fatalf("complete arrived %d ticks after start, want %d +/- a few (length/sim.MaxSpeed, plus the fleet's own job latency)", got, want)
	}
}

func TestRebuiltTripDurationCountsFromTripStarted(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.pos.m[DriverID(0)] = sim.DriverPosition{Lat: pickupP.Lat, Lng: pickupP.Lng}
	h.stream.seedAssigned("trip-1", DriverID(0))
	h.stream.add("trip-1", events.DriverArrived, struct{}{})
	h.stream.addAt("trip-1", events.TripStarted, struct{}{}, t0.Add(-30*time.Second))
	if err := h.f.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.ticks(150)

	h.cmds.mu.Lock()
	defer h.cmds.mu.Unlock()
	for _, c := range h.cmds.calls {
		if c.cmd != "complete" {
			continue
		}
		b := c.body.(api.CompleteRequest)
		if want := int64(30 + c.tick); b.DurationSeconds != want {
			t.Fatalf("durationSeconds = %d, want %d (counted from the TripStarted event)", b.DurationSeconds, want)
		}
		return
	}
	t.Fatal("complete never sent")
}

// TestCompleteDurationClampedWhenTripStartedInFuture checks a TripStarted
// time ahead of the simulator's clock yields duration 0, not the negative
// value trip-service rejects with 400.
func TestCompleteDurationClampedWhenTripStartedInFuture(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.pos.m[DriverID(0)] = sim.DriverPosition{Lat: pickupP.Lat, Lng: pickupP.Lng}
	h.stream.seedAssigned("trip-1", DriverID(0))
	h.stream.add("trip-1", events.DriverArrived, struct{}{})
	h.stream.addAt("trip-1", events.TripStarted, struct{}{}, t0.Add(time.Hour))
	if err := h.f.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.ticks(150)

	h.cmds.mu.Lock()
	defer h.cmds.mu.Unlock()
	for _, c := range h.cmds.calls {
		if c.cmd != "complete" {
			continue
		}
		if b := c.body.(api.CompleteRequest); b.DurationSeconds != 0 {
			t.Fatalf("durationSeconds = %d, want 0", b.DurationSeconds)
		}
		return
	}
	t.Fatal("complete never sent")
}

func indexOf(calls []cmdCall, cmd string) int {
	for i, c := range calls {
		if c.cmd == cmd {
			return i
		}
	}
	return -1
}

// TestTripLegTakesLongerThanTargetWhenCapped checks that a leg too long for
// sim.TripTarget at the speed cap takes proportionally longer instead of
// driving faster than sim.MaxSpeed.
func TestTripLegTakesLongerThanTargetWhenCapped(t *testing.T) {
	p := newPath([]events.Place{origin, {Lat: origin.Lat + 0.09, Lng: origin.Lng}}) // ~10 km
	speed := sim.LegSpeed(p.length(), sim.TripTarget)
	if speed != sim.MaxSpeed {
		t.Fatalf("speed = %v, want the %v m/s cap", speed, sim.MaxSpeed)
	}
	steps := 0
	for done := false; !done; steps++ {
		_, _, done = p.advance(speed * sim.TickInterval.Seconds())
	}
	want := int(p.length() / sim.MaxSpeed)
	if steps < want-2 || steps > want+2 {
		t.Fatalf("10 km trip leg took %d ticks, want %d +/- 2 (length/sim.MaxSpeed)", steps, want)
	}
}

func TestReconciliationResends(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(trip, cmd string, n int) int {
		if cmd == "arrive" && n <= 5 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}
	h.assign("trip-1", DriverID(0))
	h.ticks(150)

	if n := h.cmds.countOf("trip-1", "arrive"); n != 6 {
		t.Fatalf("arrive sent %d times, want 6", n)
	}
	if d := h.cmds.tickOf("trip-1", "arrive", 6) - h.cmds.tickOf("trip-1", "arrive", 1); d != 5 {
		t.Fatalf("6th arrive was %d ticks after the 1st, want 5 (one re-send per tick)", d)
	}
	if n := h.cmds.countOf("trip-1", "complete"); n != 1 {
		t.Fatalf("complete sent %d times, want 1", n)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle {
		t.Fatalf("driver status = %q, want idle after completing", p.Status)
	}
}

func TestCancelledTripStopsDriver(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(string, string, int) int { return http.StatusServiceUnavailable }
	h.assign("trip-1", DriverID(0))
	for h.cmds.countOf("trip-1", "arrive") < 3 {
		h.tick()
		if h.n > 100 {
			t.Fatal("arrive never sent")
		}
	}

	h.deliver("trip-1", events.RideCancelled, events.RideCancelledData{By: "rider"})
	before := h.cmds.total()
	h.ticks(10)

	if after := h.cmds.total(); after != before {
		t.Fatalf("%d commands sent after cancellation, want 0", after-before)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle || p.TripID != "" {
		t.Fatalf("position after cancel = %+v, want idle with no trip", p)
	}
}

func TestCancelDuringInFlightArrive(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(trip, cmd string, n int) int {
		if cmd == "arrive" {
			h.deliver(trip, events.RideCancelled, events.RideCancelledData{By: "rider"})
		}
		return http.StatusOK
	}
	h.assign("trip-1", DriverID(0))
	h.ticks(60)

	if n := h.cmds.countOf("trip-1", "arrive"); n != 1 {
		t.Fatalf("arrive sent %d times, want 1", n)
	}
	if n := h.cmds.countCmd("start"); n != 0 {
		t.Fatalf("start sent %d times after a cancel landed during arrive, want 0", n)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle || p.TripID != "" {
		t.Fatalf("position = %+v, want idle with empty tripId", p)
	}
}

func TestFleetGrowsToKeepIdle(t *testing.T) {
	h := newHarness(t, 40, 10)
	for i := range 35 {
		h.assign("trip-"+DriverID(i), DriverID(i))
	}
	h.tick()
	if got := h.f.size(); got != 45 {
		t.Fatalf("fleet size = %d, want 45", got)
	}
	h.ticks(3)
	if got := h.f.size(); got != 45 {
		t.Fatalf("fleet size = %d after settling, want 45", got)
	}
	if got := h.f.idle(); got != 10 {
		t.Fatalf("idle = %d, want 10", got)
	}
}

func TestFleetCappedAtMax(t *testing.T) {
	h := newHarness(t, 150, 10)
	for i := range 149 {
		h.assign("trip-"+DriverID(i), DriverID(i))
	}
	h.ticks(2)
	if got := h.f.size(); got != 150 {
		t.Fatalf("fleet size = %d, want capped at 150", got)
	}
}

func TestConflictTerminalGoesIdle(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(string, string, int) int { return http.StatusConflict }
	h.assign("trip-1", DriverID(0))
	h.ticks(3)
	h.stream.add("trip-1", events.RideCancelled, events.RideCancelledData{})
	h.ticks(40)

	if n := h.cmds.total(); n != 1 {
		t.Fatalf("%d commands sent, want 1", n)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle {
		t.Fatalf("status = %q, want idle", p.Status)
	}
}

func TestConflictAppliedEffectAdvances(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(trip, cmd string, n int) int {
		if cmd == "arrive" {
			return http.StatusConflict
		}
		return http.StatusOK
	}
	h.assign("trip-1", DriverID(0))
	h.ticks(3) // loaded and moving, so the arrival lands after the trip was read
	h.stream.add("trip-1", events.DriverArrived, struct{}{})
	h.ticks(150)

	if n := h.cmds.countOf("trip-1", "arrive"); n != 1 {
		t.Fatalf("arrive sent %d times, want 1", n)
	}
	if n := h.cmds.countOf("trip-1", "complete"); n != 1 {
		t.Fatalf("complete sent %d times, want 1: driver should treat 409 on an applied arrive as done", n)
	}
}

func TestConflictUnrelatedDropsCommand(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(string, string, int) int { return http.StatusConflict }
	h.assign("trip-1", DriverID(0))
	h.ticks(40)

	if n := h.cmds.total(); n != 1 {
		t.Fatalf("%d commands sent, want 1", n)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle {
		t.Fatalf("status = %q, want idle", p.Status)
	}
}

func TestNotFoundGoesIdle(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(string, string, int) int { return http.StatusNotFound }
	h.assign("trip-1", DriverID(0))
	h.ticks(40)

	if n := h.cmds.total(); n != 1 {
		t.Fatalf("%d commands sent, want 1", n)
	}
	if p := h.pos.last(DriverID(0)); p.Status != sim.StatusIdle {
		t.Fatalf("status = %q, want idle", p.Status)
	}
}

func TestRouteFailureRetries(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.router.failFirst = 3
	h.assign("trip-1", DriverID(0))
	h.ticks(4) // load, then 3 failed routes
	if p := h.pos.last(DriverID(0)); p.Lat != origin.Lat || p.Speed != 0 {
		t.Fatalf("driver moved despite failing routes: %+v", p)
	}
	h.ticks(150)
	if n := h.cmds.countOf("trip-1", "complete"); n != 1 {
		t.Fatalf("trip did not complete after routing recovered")
	}
}

func TestDuplicateDriverAssignedIsNoop(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.cmds.respond = func(string, string, int) int { return http.StatusServiceUnavailable }
	h.assign("trip-1", DriverID(0))
	h.ticks(10)
	h.deliver("trip-1", events.DriverAssigned, events.DriverAssignedData{DriverID: DriverID(0)})
	h.tick()
	if p := h.pos.last(DriverID(0)); p.Speed == 0 {
		t.Fatalf("duplicate DriverAssigned reset a moving driver: %+v", p)
	}
}

func TestIgnoresForeignDriver(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.assign("trip-1", "drv-999")
	h.ticks(5)
	if n := h.cmds.total(); n != 0 {
		t.Fatalf("%d commands sent for a driver outside the fleet", n)
	}
}

func TestIdlePositionCadence(t *testing.T) {
	h := newHarness(t, 1, 0)
	h.ticks(9)
	if n := h.pos.putCount(DriverID(0)); n != 3 {
		t.Fatalf("idle driver wrote %d positions in 9s, want 3 (every 3s)", n)
	}
}

// A real ticker lands a little early or late, which must not push an idle
// write to the next tick.
func TestIdlePositionCadenceWithTickerJitter(t *testing.T) {
	h := newHarness(t, 1, 0)
	for i := range 30 {
		h.tick()
		if i%2 == 0 {
			h.now = h.now.Add(-time.Millisecond)
		} else {
			h.now = h.now.Add(time.Millisecond)
		}
	}
	if n := h.pos.putCount(DriverID(0)); n != 10 {
		t.Fatalf("idle driver wrote %d positions in 30s, want 10 (every 3s)", n)
	}
}

func TestRebuildResumesTrips(t *testing.T) {
	h := &harness{t: t, now: t0}
	h.router = &fakeRouter{}
	h.cmds = &fakeCommands{respond: func(string, string, int) int { return http.StatusOK }}
	h.pos = &fakePositions{
		m: map[string]sim.DriverPosition{
			DriverID(2): {Lat: pickupP.Lat, Lng: pickupP.Lng},
			DriverID(4): {Lat: origin.Lat, Lng: origin.Lng},
		},
		puts: map[string]int{}, hist: map[string][]sim.DriverPosition{},
	}
	h.stream = &fakeStream{trips: map[string][]events.Envelope{}}
	h.stream.seedAssigned("live", DriverID(2))
	h.stream.add("live", events.DriverArrived, struct{}{})
	h.stream.seedAssigned("done", DriverID(1))
	h.stream.add("done", events.TripCompleted, events.TripCompletedData{})
	h.f = New(Config{Router: h.router, Commands: h.cmds, Positions: h.pos, Stream: h.stream,
		Rand: rand.New(rand.NewSource(1)), InitialSize: 2, MinIdle: 0, MaxSize: 150})
	if err := h.f.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}

	if got := h.f.size(); got != 5 {
		t.Fatalf("size = %d, want 5 (highest known driver index)", got)
	}
	h.ticks(150)
	if first := h.pos.history(DriverID(4))[0]; first.Lat != origin.Lat || first.Lng != origin.Lng {
		t.Fatalf("drv-005 first position = %+v, want the KV position at origin", first)
	}
	if first := h.pos.history(DriverID(2))[0]; first.Lat != pickupP.Lat {
		t.Fatalf("drv-003 first position = %+v, want the KV position at the pickup", first)
	}
	if n := h.cmds.countOf("live", "arrive"); n != 0 {
		t.Fatalf("resumed trip re-sent arrive %d times", n)
	}
	if n := h.cmds.countOf("live", "complete"); n != 1 {
		t.Fatalf("resumed trip complete sent %d times, want 1", n)
	}
	if n := h.cmds.countOf("done", "arrive"); n != 0 {
		t.Fatalf("terminal trip was driven")
	}
}

func TestHTTPCommands(t *testing.T) {
	var gotPath, gotMethod, gotCT, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod, gotCT = r.URL.Path, r.Method, r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()

	c := &HTTPCommands{BaseURL: srv.URL, HTTP: srv.Client()}
	status, err := c.Send(context.Background(), "t1", "arrive", nil)
	if err != nil || status != http.StatusConflict {
		t.Fatalf("Send = %d, %v; want 409, nil", status, err)
	}
	if gotMethod != http.MethodPost || gotPath != "/rides/t1/arrive" || gotBody != "" || gotCT != "" {
		t.Fatalf("request = %s %s body %q content-type %q", gotMethod, gotPath, gotBody, gotCT)
	}

	if _, err := c.Send(context.Background(), "t1", "complete", api.CompleteRequest{DistanceMeters: 1234, DurationSeconds: 56}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/rides/t1/complete" || gotCT != "application/json" || gotBody != `{"distanceMeters":1234,"durationSeconds":56}` {
		t.Fatalf("complete request = %s content-type %q body %q", gotPath, gotCT, gotBody)
	}

	srv.Close()
	if _, err := c.Send(context.Background(), "t1", "arrive", nil); err == nil {
		t.Fatal("want transport error")
	}
}

func TestDriverIndexRoundTrip(t *testing.T) {
	if idx, ok := driverIndex(DriverID(41)); !ok || idx != 41 {
		t.Fatalf("driverIndex round trip failed: %d %v", idx, ok)
	}
	if _, ok := driverIndex("rogue"); ok {
		t.Fatal("foreign id parsed")
	}
}

// TestHTTPCommandsEscapesTripID checks that the trip id is path-escaped, so
// it can never address a different trip-service route.
func TestHTTPCommandsEscapesTripID(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := &HTTPCommands{BaseURL: srv.URL, HTTP: srv.Client()}
	if _, err := c.Send(context.Background(), "a/b", "arrive", nil); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if gotPath != "/rides/a%2Fb/arrive" {
		t.Fatalf("path = %q, want /rides/a%%2Fb/arrive", gotPath)
	}
}
