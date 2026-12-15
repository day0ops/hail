// Package projection holds the in-memory live read model of query-service:
// every trip folded from RIDES events and every driver position from the
// driver_positions KV bucket.
package projection

import (
	"sort"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/sim"
)

// Payment statuses carried on TripView.PaymentStatus.
const (
	PaymentPending  = "pending"
	PaymentCaptured = "captured"
	PaymentFailed   = "failed"
)

// subscriberBuffer bounds each subscriber channel. A subscriber that falls
// this far behind is dropped rather than blocking the projection.
const subscriberBuffer = 256

// TripView mirrors trip-service's trip.Trip JSON, plus PaymentStatus.
type TripView struct {
	ID             string                `json:"id"`
	RiderID        string                `json:"riderId"`
	RiderTier      string                `json:"riderTier"`
	Guest          bool                  `json:"guest"`
	Pickup         events.Place          `json:"pickup"`
	Dropoff        events.Place          `json:"dropoff"`
	FareCents      int64                 `json:"fareCents"`
	Currency       string                `json:"currency"`
	PricingVersion string                `json:"pricingVersion"`
	DriverID       string                `json:"driverId,omitempty"`
	Driver         *events.DriverProfile `json:"driver,omitempty"`
	EtaSeconds     int                   `json:"etaSeconds,omitempty"`
	State          api.TripState         `json:"state"`
	Version        uint64                `json:"version"`
	RequestedAt    *time.Time            `json:"requestedAt,omitempty"`
	AssignedAt     *time.Time            `json:"assignedAt,omitempty"`
	StartedAt      *time.Time            `json:"startedAt,omitempty"`
	EndedAt        *time.Time            `json:"endedAt,omitempty"`
	PaymentStatus  string                `json:"paymentStatus,omitempty"`
}

// Terminal reports whether the trip has ended.
func (t TripView) Terminal() bool {
	return t.State.Terminal()
}

// RiderView is what one rider may see: their latest trip and, while that
// trip is live, its driver's position.
type RiderView struct {
	Trip   *TripView           `json:"trip"`
	Driver *sim.DriverPosition `json:"driver,omitempty"`
}

// OpsView is the ops console snapshot: live trips and all driver positions.
type OpsView struct {
	Trips   []TripView                    `json:"trips"`
	Drivers map[string]sim.DriverPosition `json:"drivers"`
}

// Change is one delta. Exactly one of Trip or DriverID is set. For a
// position delta, Removed marks a driver dropped from the map and Position
// is nil.
type Change struct {
	Trip     *TripView
	DriverID string
	Position *sim.DriverPosition
	Removed  bool
}

// Projection is the live read model. It is safe for concurrent use.
type Projection struct {
	mu      sync.Mutex
	trips   map[string]TripView
	latest  map[string]string // riderID -> ID of the rider's most recent trip
	drivers map[string]sim.DriverPosition
	subs    map[int]*subscriber
	nextSub int
}

// New returns an empty Projection.
func New() *Projection {
	return &Projection{
		trips:   map[string]TripView{},
		latest:  map[string]string{},
		drivers: map[string]sim.DriverPosition{},
		subs:    map[int]*subscriber{},
	}
}

// Apply folds one RIDES event into the projection. Events for a trip with no
// RideRequested are skipped, as are undecodable payloads.
func (p *Projection) Apply(e events.Envelope) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if e.Type == events.RideRequested {
		p.applyRequested(e)
		return
	}
	t, ok := p.trips[e.AggregateID]
	if !ok {
		return
	}

	switch e.Type {
	case events.DriverAssigned:
		d, err := events.Decode[events.DriverAssignedData](e)
		if err != nil {
			return
		}
		profile := d.Driver
		at := e.OccurredAt
		t.DriverID, t.Driver, t.EtaSeconds, t.AssignedAt = d.DriverID, &profile, d.EtaSeconds, &at
		t.State = api.TripDriverAssigned
	case events.DriverArrived:
		t.State = api.TripDriverArrived
	case events.TripStarted:
		at := e.OccurredAt
		t.State, t.StartedAt = api.TripInProgress, &at
	case events.TripCompleted:
		at := e.OccurredAt
		t.State, t.EndedAt, t.PaymentStatus = api.TripCompleted, &at, PaymentPending
	case events.RideCancelled:
		at := e.OccurredAt
		t.State, t.EndedAt = api.TripCancelled, &at
	case events.NoDriverFound:
		at := e.OccurredAt
		t.State, t.EndedAt = api.TripNoDriverFound, &at
	case events.PaymentCaptured:
		t.PaymentStatus = PaymentCaptured
	case events.PaymentFailed:
		t.PaymentStatus = PaymentFailed
	default:
		return
	}
	// Payment events are not trip events, so they leave Version alone.
	if e.Type != events.PaymentCaptured && e.Type != events.PaymentFailed {
		t.Version = e.Version
	}
	p.storeTrip(t)
}

func (p *Projection) applyRequested(e events.Envelope) {
	if _, dup := p.trips[e.AggregateID]; dup {
		return
	}
	d, err := events.Decode[events.RideRequestedData](e)
	if err != nil {
		return
	}
	at := e.OccurredAt
	t := TripView{
		ID: e.AggregateID, RiderID: d.RiderID, RiderTier: d.RiderTier, Guest: d.Guest,
		Pickup: d.Pickup, Dropoff: d.Dropoff, FareCents: d.FareCents,
		Currency: d.Currency, PricingVersion: d.PricingVersion,
		State: api.TripRequested, Version: e.Version, RequestedAt: &at,
	}
	if cur, ok := p.trips[p.latest[d.RiderID]]; !ok || !at.Before(*cur.RequestedAt) {
		p.latest[d.RiderID] = t.ID
	}
	p.storeTrip(t)
}

// storeTrip saves t and notifies subscribers. Callers hold p.mu.
func (p *Projection) storeTrip(t TripView) {
	p.trips[t.ID] = t
	snapshot := t
	p.publish(Change{Trip: &snapshot})
}

// SetPosition records a driver's latest position.
func (p *Projection) SetPosition(id string, pos sim.DriverPosition) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drivers[id] = pos
	p.publish(Change{DriverID: id, Position: &pos})
}

// RemovePosition drops a driver from the map and tells subscribers.
func (p *Projection) RemovePosition(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.drivers, id)
	p.publish(Change{DriverID: id, Removed: true})
}

// RiderView returns the rider's most recent trip, including a terminal one.
// Driver is set only while that trip is live and the driver is known.
func (p *Projection) RiderView(riderID string) RiderView {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.riderView(riderID)
}

func (p *Projection) riderView(riderID string) RiderView {
	t, ok := p.trips[p.latest[riderID]]
	if !ok {
		return RiderView{}
	}
	v := RiderView{Trip: &t}
	if !t.Terminal() && t.DriverID != "" {
		if pos, ok := p.drivers[t.DriverID]; ok {
			v.Driver = &pos
		}
	}
	return v
}

// current returns the rider's latest trip ID and, while that trip is live,
// its driver ID. Callers hold p.mu.
func (p *Projection) current(riderID string) (tripID, driverID string) {
	t, ok := p.trips[p.latest[riderID]]
	if !ok {
		return "", ""
	}
	if t.Terminal() {
		return t.ID, ""
	}
	return t.ID, t.DriverID
}

// OpsView returns live (non-terminal) trips and all driver positions.
func (p *Projection) OpsView() OpsView {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.opsView()
}

func (p *Projection) opsView() OpsView {
	v := OpsView{Trips: []TripView{}, Drivers: make(map[string]sim.DriverPosition, len(p.drivers))}
	for _, t := range p.trips {
		if !t.Terminal() {
			v.Trips = append(v.Trips, t)
		}
	}
	sort.Slice(v.Trips, func(i, j int) bool {
		a, b := v.Trips[i], v.Trips[j]
		if !a.RequestedAt.Equal(*b.RequestedAt) {
			return a.RequestedAt.Before(*b.RequestedAt)
		}
		return a.ID < b.ID
	})
	for id, pos := range p.drivers {
		v.Drivers[id] = pos
	}
	return v
}

// subscriber is one change feed. A non-empty riderID restricts it to what
// that rider may see, decided under the projection lock at publish time.
type subscriber struct {
	ch      chan Change
	riderID string
}

// Subscribe returns a channel of every subsequent change and a cancel func.
// The channel is closed when cancel is called or when the subscriber falls
// too far behind and is dropped.
func (p *Projection) Subscribe() (<-chan Change, func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.subscribe("")
}

// SubscribeRider takes the rider's snapshot and subscribes under one lock, so
// no change is lost or replayed between the snapshot and the stream. Only
// changes to the rider's latest trip, and positions of that trip's driver
// while it is live, are delivered.
func (p *Projection) SubscribeRider(riderID string) (RiderView, <-chan Change, func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, cancel := p.subscribe(riderID)
	return p.riderView(riderID), ch, cancel
}

// SubscribeOps is Subscribe with an atomic ops snapshot.
func (p *Projection) SubscribeOps() (OpsView, <-chan Change, func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ch, cancel := p.subscribe("")
	return p.opsView(), ch, cancel
}

// subscribe registers a subscriber. Callers hold p.mu.
func (p *Projection) subscribe(riderID string) (<-chan Change, func()) {
	id := p.nextSub
	p.nextSub++
	s := &subscriber{ch: make(chan Change, subscriberBuffer), riderID: riderID}
	p.subs[id] = s
	return s.ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.drop(id)
	}
}

// drop closes and removes a subscriber if still registered. Callers hold p.mu.
func (p *Projection) drop(id int) {
	if s, ok := p.subs[id]; ok {
		delete(p.subs, id)
		close(s.ch)
	}
}

// visible reports whether s may see c. Callers hold p.mu.
func (p *Projection) visible(s *subscriber, c Change) bool {
	if s.riderID == "" {
		return true
	}
	tripID, driverID := p.current(s.riderID)
	if c.Trip != nil {
		return c.Trip.ID == tripID
	}
	return driverID != "" && c.DriverID == driverID
}

// publish fans c out without ever blocking: a subscriber whose buffer is
// full is dropped, and its client reconnects for a fresh snapshot. Callers
// hold p.mu.
func (p *Projection) publish(c Change) {
	for id, s := range p.subs {
		if !p.visible(s, c) {
			continue
		}
		select {
		case s.ch <- c:
		default:
			p.drop(id)
		}
	}
}
