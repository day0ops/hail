// Package evidence aggregates what the console shows next to each scenario
// (spec 7.3): trips and domain events from RIDES, telemetry from OPS, proxy
// metrics from Prometheus and query-service readiness from the cluster. It
// also relays the live events to the console feed.
package evidence

import (
	"math"
	"slices"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/sim"
)

// OPS subjects ops-api reads. It publishes StepSubject itself, and
// ProbeSubject from the rogue-probe action.
const (
	QuoteSubject  = "ops.quote"
	MatchSubject  = "ops.match"
	ReplaySubject = "ops.replay"
	StepSubject   = "ops.step"
	ProbeSubject  = "ops.probe"
)

// Feed event names.
const (
	FeedDomain = "domain"
	FeedProbe  = "probe"
	FeedStep   = "step"
	FeedReplay = "replay"
)

// Match outcomes reported on ops.match.
const (
	MatchAssigned = "assigned"
	MatchFailed   = "failed"
	MatchNoDriver = "no_driver"
)

// QuoteEvent is the ops.quote payload trip-service publishes per quote.
type QuoteEvent struct {
	Version string `json:"version"`
	Tier    string `json:"tier"`
}

// MatchEvent is the ops.match payload dispatch publishes per attempt.
// LatencyMs is that attempt's duration.
type MatchEvent struct {
	TripID    string `json:"tripId"`
	Outcome   string `json:"outcome"`
	Attempt   int    `json:"attempt"`
	LatencyMs int64  `json:"latencyMs"`
}

// ReplayEvent is the ops.replay payload each query-service replica
// publishes when its replay finishes. At is when it was published.
type ReplayEvent struct {
	Replayed   int       `json:"replayed"`
	Total      int       `json:"total"`
	DurationMs int64     `json:"durationMs"`
	Pod        string    `json:"pod"`
	At         time.Time `json:"at"`
}

// StepEvent is the ops.step payload: a scenario moved to Step, 0 when
// reverted.
type StepEvent struct {
	Scenario string    `json:"scenario"`
	Step     int       `json:"step"`
	Label    string    `json:"label"`
	At       time.Time `json:"at"`
}

// DomainEvent is a RIDES event as the feed shows it. TraceID is set on
// RideRequested only, for the console's trace links.
type DomainEvent struct {
	Type    string    `json:"type"`
	TripID  string    `json:"tripId"`
	Guest   bool      `json:"guest"`
	TraceID string    `json:"traceId,omitempty"`
	At      time.Time `json:"at"`
}

// View is the GET /evidence body. Rates and splits cover the last 60 s,
// mirror ETAs the last 3 minutes.
// Pointer fields are null when their source has no data or failed.
type View struct {
	Counters  Counters  `json:"counters"`
	Tiles     Tiles     `json:"tiles"`
	Scenarios Scenarios `json:"scenarios"`
}

// Counters are the console's always-on counters.
type Counters struct {
	ActiveTrips     int     `json:"activeTrips"`
	Drivers         int     `json:"drivers"`
	EventsPerSecond float64 `json:"eventsPerSecond"`
}

// Tiles are the console's always-on rate tiles; the HTTP ones come from
// waypoint metrics.
type Tiles struct {
	TripsPerMinute   int      `json:"tripsPerMinute"`
	HTTP4xxPerMinute *float64 `json:"http4xxPerMinute"`
	HTTP5xxPerMinute *float64 `json:"http5xxPerMinute"`
}

// Scenarios holds each scenario's evidence, keyed by its evidence name.
type Scenarios struct {
	Quotes       VersionCounts              `json:"quotes"`
	QuotesByTier QuotesByTier               `json:"quotesByTier"`
	Mirror       Mirror                     `json:"mirror"`
	Matching     Matching                   `json:"matching"`
	Egress       Egress                     `json:"egress"`
	Probes       map[string]api.ProbeResult `json:"probes"`
	Replay       Replay                     `json:"replay"`
}

// VersionCounts counts quotes by pricing version.
type VersionCounts struct {
	V1 int `json:"v1"`
	V2 int `json:"v2"`
}

// QuotesByTier splits quote counts by rider tier.
type QuotesByTier struct {
	Standard VersionCounts `json:"standard"`
	Beta     VersionCounts `json:"beta"`
}

// VersionValues is a metric per matching version.
type VersionValues struct {
	V1 *float64 `json:"v1"`
	V2 *float64 `json:"v2"`
}

// Mirror is the dispatch-mirror evidence.
type Mirror struct {
	EtaP50Seconds     VersionValues `json:"etaP50Seconds"`
	MirroredPerMinute *float64      `json:"mirroredPerMinute"`
}

// Matching is the fault-injection and resilience evidence. Time to match
// is the rider-visible RideRequested to DriverAssigned time of trips
// assigned in the window, retries included. Failures and the success rate
// count ops.match attempts: failures are failed and no_driver outcomes; the
// success rate is assigned over assigned plus failures, null without
// either.
type Matching struct {
	Searching              int      `json:"searching"`
	TimeToMatchP50Ms       *int64   `json:"timeToMatchP50Ms"`
	MatchFailuresPerMinute int      `json:"matchFailuresPerMinute"`
	MatchSuccessRate       *float64 `json:"matchSuccessRate"`
	RetriesPerMinute       *float64 `json:"retriesPerMinute"`
	EjectionsActive        *float64 `json:"ejectionsActive"`
}

// Egress is the egress-control evidence: payments captured and the last
// exfil probe.
type Egress struct {
	CapturesPerMinute int              `json:"capturesPerMinute"`
	Exfil             *api.ProbeResult `json:"exfil"`
}

// rebuildingHold keeps Rebuilding true after a replay. A rebuild can end
// between two polls of the pods, or of the console, which polls every second.
const rebuildingHold = 2 * time.Second

// Replay is the replay evidence. Rebuilding is true while any
// query-service pod is not ready and for rebuildingHold after a replay;
// LastReplay is the most recent replica's replay.
type Replay struct {
	Rebuilding *bool        `json:"rebuilding"`
	LastReplay *ReplayEvent `json:"lastReplay"`
}

// promValues are the latest Prometheus results; nil when absent.
type promValues struct {
	etaV1, etaV2, mirrored, retries, ejections, http4xx, http5xx *float64
}

// Feed receives the live events the aggregator relays.
type Feed interface {
	Publish(name string, v any)
}

// Aggregator folds the evidence sources into a View. The zero value is not
// usable; call New.
type Aggregator struct {
	// Trips is the live trip map, shared with the rogue-probe action.
	Trips *Trips
	feed  Feed

	mu         sync.Mutex
	rides      window[string]
	quotes     window[QuoteEvent]
	matches    window[MatchEvent]
	matchTimes window[time.Duration]
	probes     map[string]api.ProbeResult
	replays    map[string]ReplayEvent
	lastReplay *ReplayEvent
	drivers    map[string]time.Time
	lastTrip   time.Time
	prom       promValues
	rebuilding *bool
}

// New returns an empty Aggregator relaying live events to feed.
func New(feed Feed) *Aggregator {
	return &Aggregator{
		Trips:   NewTrips(),
		feed:    feed,
		probes:  map[string]api.ProbeResult{},
		replays: map[string]ReplayEvent{},
		drivers: map[string]time.Time{},
	}
}

// Reset forgets every trip, event window, probe result, replay and driver,
// for a demo reset that purges RIDES and the driver positions: a purge does
// not reach the positions watch, and the new fleet reports itself again.
// Prometheus values and pod readiness are live state and are kept.
func (a *Aggregator) Reset() {
	a.Trips.reset()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rides = window[string]{}
	a.quotes = window[QuoteEvent]{}
	a.matches = window[MatchEvent]{}
	a.matchTimes = window[time.Duration]{}
	a.probes = map[string]api.ProbeResult{}
	a.replays = map[string]ReplayEvent{}
	a.lastReplay = nil
	a.lastTrip = time.Time{}
	clear(a.drivers)
}

// LastTripEvent returns when the newest trip event (any RIDES event but a
// payment) was stored, zero when none has been seen since start or Reset.
func (a *Aggregator) LastTripEvent() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastTrip
}

// ride records RIDES event e, stored at at, and relays it to the feed when
// live (not part of the startup backlog).
func (a *Aggregator) ride(now time.Time, e events.Envelope, at time.Time, traceID string, live bool) {
	u := a.Trips.apply(e, at)
	a.mu.Lock()
	a.rides.add(now, at, e.Type)
	if e.Type != events.PaymentCaptured && e.Type != events.PaymentFailed && at.After(a.lastTrip) {
		a.lastTrip = at
	}
	if u.assigned {
		a.matchTimes.add(now, at, u.timeToMatch)
	}
	a.mu.Unlock()
	if !live {
		return
	}
	ev := DomainEvent{Type: e.Type, TripID: e.AggregateID, Guest: u.guest, At: e.OccurredAt}
	if e.Type == events.RideRequested {
		ev.TraceID = traceID
	}
	a.feed.Publish(FeedDomain, ev)
}

func (a *Aggregator) quote(now, at time.Time, q QuoteEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.quotes.add(now, at, q)
}

func (a *Aggregator) match(now, at time.Time, m MatchEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.matches.add(now, at, m)
}

// replay records r and relays it, once per pod: a repeat of a pod's last
// replay is dropped.
func (a *Aggregator) replay(r ReplayEvent) {
	a.mu.Lock()
	prev, seen := a.replays[r.Pod]
	if seen && prev.Replayed == r.Replayed && prev.Total == r.Total && prev.DurationMs == r.DurationMs {
		a.mu.Unlock()
		return
	}
	a.replays[r.Pod] = r
	if a.lastReplay == nil || !r.At.Before(a.lastReplay.At) {
		a.lastReplay = &r
	}
	a.mu.Unlock()
	a.feed.Publish(FeedReplay, r)
}

func (a *Aggregator) probe(p api.ProbeResult) {
	a.mu.Lock()
	a.probes[p.Probe] = p
	a.mu.Unlock()
	a.feed.Publish(FeedProbe, p)
}

func (a *Aggregator) step(s StepEvent) {
	a.feed.Publish(FeedStep, s)
}

func (a *Aggregator) setDriver(id string, updatedAt time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drivers[id] = updatedAt
}

func (a *Aggregator) removeDriver(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.drivers, id)
}

func (a *Aggregator) setProm(v promValues) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.prom = v
}

func (a *Aggregator) setRebuilding(v *bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rebuilding = v
}

// Snapshot returns the evidence at now.
func (a *Aggregator) Snapshot(now time.Time) View {
	active, searching := a.Trips.counts(now)

	a.mu.Lock()
	defer a.mu.Unlock()
	var v View
	v.Counters.ActiveTrips = active
	for _, at := range a.drivers {
		if now.Sub(at) <= sim.StaleAfter {
			v.Counters.Drivers++
		}
	}

	rides := a.rides.values(now)
	v.Counters.EventsPerSecond = float64(len(rides)) / windowSpan.Seconds()
	for _, typ := range rides {
		switch typ {
		case events.RideRequested:
			v.Tiles.TripsPerMinute++
		case events.PaymentCaptured:
			v.Scenarios.Egress.CapturesPerMinute++
		}
	}
	v.Tiles.HTTP4xxPerMinute = a.prom.http4xx
	v.Tiles.HTTP5xxPerMinute = a.prom.http5xx

	for _, q := range a.quotes.values(now) {
		countVersion(&v.Scenarios.Quotes, q.Version)
		switch q.Tier {
		case "standard":
			countVersion(&v.Scenarios.QuotesByTier.Standard, q.Version)
		case "beta":
			countVersion(&v.Scenarios.QuotesByTier.Beta, q.Version)
		}
	}

	v.Scenarios.Mirror = Mirror{
		EtaP50Seconds:     VersionValues{V1: a.prom.etaV1, V2: a.prom.etaV2},
		MirroredPerMinute: a.prom.mirrored,
	}
	v.Scenarios.Matching = a.matching(now, searching)

	if p, ok := a.probes["exfil"]; ok {
		v.Scenarios.Egress.Exfil = &p
	}
	v.Scenarios.Probes = make(map[string]api.ProbeResult, len(a.probes))
	for k, p := range a.probes {
		v.Scenarios.Probes[k] = p
	}
	v.Scenarios.Replay = Replay{Rebuilding: a.rebuilding, LastReplay: a.lastReplay}
	if a.lastReplay != nil && now.Sub(a.lastReplay.At) < rebuildingHold {
		held := true
		v.Scenarios.Replay.Rebuilding = &held
	}
	return v
}

func (a *Aggregator) matching(now time.Time, searching int) Matching {
	m := Matching{
		Searching:        searching,
		RetriesPerMinute: a.prom.retries,
		EjectionsActive:  a.prom.ejections,
	}
	if times := a.matchTimes.values(now); len(times) > 0 {
		slices.Sort(times)
		p50 := times[(len(times)-1)/2].Milliseconds()
		m.TimeToMatchP50Ms = &p50
	}
	var assigned int
	for _, e := range a.matches.values(now) {
		switch e.Outcome {
		case MatchAssigned:
			assigned++
		case MatchFailed, MatchNoDriver:
			m.MatchFailuresPerMinute++
		}
	}
	if n := assigned + m.MatchFailuresPerMinute; n > 0 {
		rate := float64(assigned) / float64(n)
		m.MatchSuccessRate = &rate
	}
	return m
}

func countVersion(c *VersionCounts, version string) {
	switch version {
	case "v1":
		c.V1++
	case "v2":
		c.V2++
	}
}

// finite returns v, or nil when it is NaN or infinite (no JSON form).
func finite(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}
