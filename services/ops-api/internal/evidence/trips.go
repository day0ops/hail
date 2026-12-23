package evidence

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
)

// simRiderPrefix starts every rider-simulator rider id.
const simRiderPrefix = "00000000-0000-0000-0000-"

// searchingAfter is when a requested trip counts as "still searching",
// matching the rider UI's threshold.
const searchingAfter = 10 * time.Second

// endedRetention keeps an ended trip long enough for its payment event to
// find the trip's guest flag.
const endedRetention = 2 * time.Minute

// maxTripAge drops a trip whose terminal event never arrived: spec 11's
// worst-case trip is about 25 min.
const maxTripAge = 30 * time.Minute

// pruneEvery bounds how often ended and abandoned trips are swept.
const pruneEvery = 30 * time.Second

type trip struct {
	state       api.TripState
	riderID     string
	guest       bool
	requestedAt time.Time
	endedAt     time.Time
}

// Trips tracks every live trip from RIDES. It is safe for concurrent use.
type Trips struct {
	mu        sync.Mutex
	byID      map[string]*trip
	lastPrune time.Time
	// Now defaults to time.Now.
	Now func() time.Time
}

// NewTrips returns an empty Trips.
func NewTrips() *Trips {
	return &Trips{byID: map[string]*trip{}}
}

// stateAfter maps the trip events that move a trip to their new state.
var stateAfter = map[string]api.TripState{
	events.DriverAssigned: api.TripDriverAssigned,
	events.DriverArrived:  api.TripDriverArrived,
	events.TripStarted:    api.TripInProgress,
	events.TripCompleted:  api.TripCompleted,
	events.RideCancelled:  api.TripCancelled,
	events.NoDriverFound:  api.TripNoDriverFound,
}

// tripUpdate is what applying one event learned: the trip's guest flag
// and, when the event first assigned a driver, the time to match.
type tripUpdate struct {
	guest       bool
	assigned    bool
	timeToMatch time.Duration
}

// apply records e, stored in RIDES at at. Events of a trip it never saw
// requested are ignored.
func (t *Trips) apply(e events.Envelope, at time.Time) tripUpdate {
	t.mu.Lock()
	defer t.mu.Unlock()
	if at.Sub(t.lastPrune) > pruneEvery {
		t.prune(at)
	}
	if e.Type == events.RideRequested {
		d, err := events.Decode[events.RideRequestedData](e)
		if err != nil {
			log.Printf("ops-api: skip %s %s: %v", e.Type, e.AggregateID, err)
			return tripUpdate{}
		}
		t.byID[e.AggregateID] = &trip{
			state:       api.TripRequested,
			riderID:     d.RiderID,
			guest:       d.Guest,
			requestedAt: e.OccurredAt,
		}
		return tripUpdate{guest: d.Guest}
	}
	tr, ok := t.byID[e.AggregateID]
	if !ok {
		return tripUpdate{}
	}
	u := tripUpdate{guest: tr.guest}
	if s, ok := stateAfter[e.Type]; ok && !tr.state.Terminal() {
		if tr.state == api.TripRequested && s == api.TripDriverAssigned {
			u.assigned = true
			u.timeToMatch = e.OccurredAt.Sub(tr.requestedAt)
		}
		tr.state = s
		if s.Terminal() {
			tr.endedAt = at
		}
	}
	return u
}

func (t *Trips) prune(now time.Time) {
	t.lastPrune = now
	for id, tr := range t.byID {
		if tr.state.Terminal() && now.Sub(tr.endedAt) > endedRetention || abandoned(tr, now) {
			delete(t.byID, id)
		}
	}
}

// abandoned reports a trip still open past maxTripAge at now.
func abandoned(tr *trip, now time.Time) bool {
	return !tr.state.Terminal() && now.Sub(tr.requestedAt) > maxTripAge
}

func (t *Trips) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byID = map[string]*trip{}
	t.lastPrune = time.Time{}
}

// counts returns how many trips are not yet ended, and how many of those
// have been waiting for a driver longer than searchingAfter at now.
func (t *Trips) counts(now time.Time) (active, searching int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, tr := range t.byID {
		if tr.state.Terminal() || abandoned(tr, now) {
			continue
		}
		active++
		if tr.state == api.TripRequested && now.Sub(tr.requestedAt) > searchingAfter {
			searching++
		}
	}
	return active, searching
}

// PickProbeTrip returns an in-progress trip of a simulated, non-guest
// rider, the only kind a rogue probe may complete, or false if there is
// none.
func (t *Trips) PickProbeTrip() (string, bool) {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, tr := range t.byID {
		if tr.state == api.TripInProgress && !abandoned(tr, now) && !tr.guest && strings.HasPrefix(tr.riderID, simRiderPrefix) {
			return id, true
		}
	}
	return "", false
}

func (t *Trips) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}
