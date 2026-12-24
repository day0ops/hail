// Package fleet simulates the driver fleet: positions, pacing and the
// arrive/start/complete lifecycle commands.
package fleet

import (
	"context"
	"fmt"
	"log"
	"maps"
	"math"
	"math/rand"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/pkg/sim"
)

// Router is the routing backend, satisfied by *osrm.Client.
type Router interface {
	Route(ctx context.Context, from, to events.Place) (osrm.Route, error)
	Nearest(ctx context.Context, p events.Place) (events.Place, string, error)
}

// Commands sends a driver lifecycle command to trip-service and returns the
// HTTP status. cmd is arrive, start or complete.
type Commands interface {
	Send(ctx context.Context, tripID, cmd string, body any) (status int, err error)
}

// Positions persists driver positions.
type Positions interface {
	Put(ctx context.Context, driverID string, p sim.DriverPosition) error
	Load(ctx context.Context) (map[string]sim.DriverPosition, error)
}

// Stream reads trip events from RIDES.
type Stream interface {
	LoadTrip(ctx context.Context, tripID string) ([]events.Envelope, error)
	LoadAll(ctx context.Context) ([]events.Envelope, uint64, error)
	Follow(ctx context.Context, fromSeq uint64, fn func(events.Envelope)) error
}

// Config wires a Fleet. Sizes are explicit; the service passes 20, 8
// and 120.
type Config struct {
	Router    Router
	Commands  Commands
	Positions Positions
	Stream    Stream
	Rand      *rand.Rand
	// InitialSize is the minimum fleet size; MinIdle is the idle count the
	// fleet grows to keep, up to MaxSize.
	InitialSize, MinIdle, MaxSize int
}

// Fleet is the set of simulated drivers.
type Fleet struct {
	cfg Config

	mu      sync.Mutex
	drivers []*driver
	byID    map[string]*driver
	lastSeq uint64
}

// New returns an empty fleet; call Rebuild (or Run) to populate it.
func New(cfg Config) *Fleet {
	return &Fleet{cfg: cfg, byID: map[string]*driver{}}
}

// size returns the number of drivers.
func (f *Fleet) size() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.drivers)
}

// idle returns the number of idle drivers.
func (f *Fleet) idle() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.idleLocked()
}

func (f *Fleet) idleLocked() int {
	n := 0
	for _, d := range f.drivers {
		if d.phase == phaseIdle {
			n++
		}
	}
	return n
}

// callTimeout bounds each outbound call (routing, command, stream read, KV
// write) below sim.TickInterval, so one slow dependency delays a tick by less
// than a tick and cannot stall the other drivers.
const callTimeout = 800 * time.Millisecond

// maxConcurrent bounds in-flight calls per Tick.
const maxConcurrent = 32

// Tick advances every driver one step: drivers on a path move, drivers
// waiting on something (routing, a command, trip details) make that call,
// and positions are written. Calls run concurrently and Tick returns once
// they finish. State is never locked across a call.
func (f *Fleet) Tick(ctx context.Context, now time.Time) {
	f.mu.Lock()
	var jobs []func(context.Context)
	for _, d := range f.drivers {
		if j := f.plan(d, now); j != nil {
			jobs = append(jobs, j)
		}
	}
	f.mu.Unlock()
	runAll(ctx, jobs)

	f.mu.Lock()
	f.grow()
	writes := f.positionWrites(now)
	f.mu.Unlock()
	runAll(ctx, writes)
}

// plan moves d or returns the call it is waiting on. Caller holds f.mu.
func (f *Fleet) plan(d *driver, now time.Time) func(context.Context) {
	switch {
	case !d.seeded:
		return f.snapJob(d)
	case d.phase == phaseResolve:
		return f.loadJob(d)
	case d.path != nil:
		d.step()
		return nil
	case d.phase == phaseArrive:
		return f.sendJob(d, cmdArrive, now)
	case d.phase == phaseStart:
		if now.Before(d.dwellUntil) {
			return nil
		}
		return f.sendJob(d, cmdStart, now)
	case d.phase == phaseComplete:
		return f.sendJob(d, cmdComplete, now)
	}
	if d.phase == phaseIdle && !d.hasDest {
		d.dest, d.hasDest = geo.RandomPoint(f.cfg.Rand), true
	}
	return f.routeJob(d, now)
}

// snapJob road-snaps a freshly seeded position.
func (f *Fleet) snapJob(d *driver) func(context.Context) {
	from := d.pos
	return func(ctx context.Context) {
		snapped, _, err := f.cfg.Router.Nearest(ctx, from)
		if err != nil {
			log.Printf("driver-simulator: snap %s: %v", d.id, err)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		d.pos, d.seeded, d.dirty = snapped, true, true
	}
}

// loadJob fetches the details of a newly assigned trip.
func (f *Fleet) loadJob(d *driver) func(context.Context) {
	gen, tripID := d.gen, d.tripID
	return func(ctx context.Context) {
		evs, err := f.cfg.Stream.LoadTrip(ctx, tripID)
		if err != nil {
			log.Printf("driver-simulator: load trip %s: %v", tripID, err)
			return
		}
		s := foldTrip(evs)
		f.mu.Lock()
		defer f.mu.Unlock()
		if d.gen != gen {
			return
		}
		if !s.drivable(d.id) {
			d.goIdle()
			return
		}
		d.resume(s)
	}
}

// routeJob fetches the road route for d's current leg. A failure keeps the
// driver where it is; the next tick tries again, with a fresh destination
// for an idle cruise.
func (f *Fleet) routeJob(d *driver, now time.Time) func(context.Context) {
	gen, ph, from := d.gen, d.phase, d.pos
	to, target := d.routeTarget()
	return func(ctx context.Context) {
		r, err := f.cfg.Router.Route(ctx, from, to)
		if err == nil && len(r.Points) == 0 {
			err = osrm.ErrNoRoute
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if d.gen != gen || d.phase != ph {
			return
		}
		if err != nil {
			log.Printf("driver-simulator: route %s: %v", d.id, err)
			d.hasDest = false
			return
		}
		d.path = newPath(r.Points)
		d.leg = sim.LegSpeed(d.path.length(), target)
		if ph == phaseTrip {
			d.tripDistance = d.path.length()
			if d.startedAt.IsZero() { // no TripStarted time on record
				d.startedAt = now
			}
		}
		d.hasDest = false
	}
}

// sendJob sends a pending lifecycle command. 200 advances the driver. 404
// and a 409 that the trip's events do not explain send it idle; any other
// outcome leaves the command pending for the next tick.
func (f *Fleet) sendJob(d *driver, cmd string, now time.Time) func(context.Context) {
	gen, tripID := d.gen, d.tripID
	var body any
	if cmd == cmdComplete {
		// trip-service answers 400 to negative values, which would leave
		// the command pending forever; clock skew or a backward clock
		// jump can make the elapsed time negative.
		body = api.CompleteRequest{
			DistanceMeters:  max(0, int64(math.Round(d.tripDistance))),
			DurationSeconds: max(0, int64(math.Round(now.Sub(d.startedAt).Seconds()))),
		}
	}
	return func(ctx context.Context) {
		status, err := f.cfg.Commands.Send(ctx, tripID, cmd, body)
		if err != nil {
			log.Printf("driver-simulator: %s trip %s: %v", cmd, tripID, err)
			return
		}
		var advance bool
		switch status {
		case http.StatusOK:
			advance = true
		case http.StatusNotFound:
		case http.StatusConflict:
			evs, err := f.cfg.Stream.LoadTrip(ctx, tripID)
			if err != nil {
				log.Printf("driver-simulator: re-read trip %s: %v", tripID, err)
				return
			}
			s := foldTrip(evs)
			advance = s.drivable(d.id) && s.applied(cmd)
		default:
			log.Printf("driver-simulator: %s trip %s: status %d", cmd, tripID, status)
			return
		}

		f.mu.Lock()
		defer f.mu.Unlock()
		if d.gen != gen {
			return
		}
		if !advance {
			d.goIdle()
			return
		}
		switch cmd {
		case cmdArrive:
			d.phase, d.dwellUntil = phaseStart, now.Add(sim.Dwell)
		case cmdStart:
			d.phase, d.path, d.startedAt = phaseTrip, nil, now
		case cmdComplete:
			d.goIdle()
		}
	}
}

// grow adds drivers until MinIdle are idle or MaxSize is reached. Caller
// holds f.mu.
func (f *Fleet) grow() {
	idle := f.idleLocked()
	for idle < f.cfg.MinIdle && len(f.drivers) < f.cfg.MaxSize {
		f.addDriver(geo.RandomPoint(f.cfg.Rand))
		idle++
	}
}

// addDriver appends the next driver, unseeded until its position is
// road-snapped. Caller holds f.mu.
func (f *Fleet) addDriver(at events.Place) *driver {
	i := len(f.drivers)
	d := &driver{id: DriverID(i), profile: sim.ProfileFor(i), pos: at}
	f.drivers = append(f.drivers, d)
	f.byID[d.id] = d
	return d
}

// positionWrites returns the writes due now: every tick for a busy driver,
// every IdleWriteEvery for an idle one, and any state change. Caller holds
// f.mu.
func (f *Fleet) positionWrites(now time.Time) []func(context.Context) {
	var writes []func(context.Context)
	for _, d := range f.drivers {
		if !d.seeded {
			continue
		}
		// Half a tick of slack: a tick a moment early must not delay the write by a whole tick.
		if !d.dirty && d.phase == phaseIdle && now.Sub(d.lastWrite) < IdleWriteEvery-sim.TickInterval/2 {
			continue
		}
		d.lastWrite, d.dirty = now, false
		id, pos := d.id, d.position(now)
		writes = append(writes, func(ctx context.Context) {
			if err := f.cfg.Positions.Put(ctx, id, pos); err != nil {
				log.Printf("driver-simulator: %v", err)
			}
		})
	}
	return writes
}

// runAll runs jobs concurrently, each under callTimeout, and waits for all.
func runAll(ctx context.Context, jobs []func(context.Context)) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxConcurrent)
	for _, j := range jobs {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			cctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			j(cctx)
		}()
	}
	wg.Wait()
}

// OnEvent reacts to a live RIDES event: DriverAssigned for one of this
// fleet's drivers starts that driver on the trip (a repeat for a trip it
// already has is a no-op), and any terminal event for a trip a driver holds
// sends it idle. It does no I/O; trip details are loaded on the next Tick.
func (f *Fleet) OnEvent(e events.Envelope) {
	switch {
	case e.Type == events.DriverAssigned:
		data, err := events.Decode[events.DriverAssignedData](e)
		if err != nil {
			log.Printf("driver-simulator: %v", err)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		d := f.byID[data.DriverID]
		if d == nil || d.tripID == e.AggregateID {
			return
		}
		if d.phase != phaseIdle {
			log.Printf("driver-simulator: %s assigned %s while on %s, ignoring", d.id, e.AggregateID, d.tripID)
			return
		}
		d.assign(e.AggregateID)
	case isTerminal(e.Type):
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, d := range f.drivers {
			if d.tripID == e.AggregateID {
				d.goIdle()
			}
		}
	}
}

// Rebuild restores the fleet from RIDES (non-terminal trips with an
// assigned driver) and the position bucket. It must run once, before Tick.
func (f *Fleet) Rebuild(ctx context.Context) error {
	evs, lastSeq, err := f.cfg.Stream.LoadAll(ctx)
	if err != nil {
		return fmt.Errorf("fleet: load trips: %w", err)
	}
	positions, err := f.cfg.Positions.Load(ctx)
	if err != nil {
		return fmt.Errorf("fleet: load positions: %w", err)
	}

	byTrip := map[string][]events.Envelope{}
	for _, e := range evs {
		byTrip[e.AggregateID] = append(byTrip[e.AggregateID], e)
	}
	live := map[string]tripWork{}
	for id, tevs := range byTrip {
		if s := foldTrip(tevs); s.driverID != "" && !s.terminal {
			live[s.driverID] = tripWork{id, s}
		}
	}

	size := f.cfg.InitialSize
	for _, id := range slices.Concat(slices.Collect(maps.Keys(positions)), slices.Collect(maps.Keys(live))) {
		if i, ok := driverIndex(id); ok {
			size = max(size, i+1)
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	f.drivers, f.byID, f.lastSeq = nil, map[string]*driver{}, lastSeq
	for range size {
		f.addDriver(geo.RandomPoint(f.cfg.Rand))
	}
	for id, p := range positions {
		if d := f.byID[id]; d != nil {
			d.pos, d.heading, d.seeded = events.Place{Lat: p.Lat, Lng: p.Lng}, p.Heading, true
		}
	}
	for id, w := range live {
		if d := f.byID[id]; d != nil {
			d.assign(w.tripID)
			d.resume(w.state)
		}
	}
	return nil
}

type tripWork struct {
	tripID string
	state  tripState
}

// Run rebuilds, then ticks every sim.TickInterval and applies live events until
// ctx is done. The live subscription starts right after the last event
// Rebuild saw, so none is missed or applied twice. It returns nil on ctx
// cancellation and an error if the rebuild fails or the event stream stops.
func (f *Fleet) Run(ctx context.Context) error {
	if err := f.Rebuild(ctx); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		t := time.NewTicker(sim.TickInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				f.Tick(ctx, now)
			}
		}
	}()

	f.mu.Lock()
	from := f.lastSeq + 1
	f.mu.Unlock()
	return f.cfg.Stream.Follow(ctx, from, f.OnEvent)
}
