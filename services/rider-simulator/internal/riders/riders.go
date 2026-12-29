// Package riders simulates the rider population: a fixed set of riders that
// keep a bounded number of trips active, plus unsampled "browsing" quote
// traffic.
package riders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/sim"
)

// Simulation parameters. 7-9 short trips keep the console map readable;
// about 2-3 bookings a minute (some minutes have none) still give every
// matching scenario evidence on simulator traffic alone. Pickups up to 120
// s, because 20 cars spread over the city rarely sit within 60 s.
// defaultRiders must not exceed the realm's sim riders.
const (
	defaultRiders    = 20
	defaultBrowseQPS = 20
	minActive        = 7
	maxActive        = 9
	// startSpread staggers the riders' first rides over about one cycle,
	// from when each can first quote; starting together, they would book
	// in one wave every cycle.
	startSpread   = 2 * time.Minute
	retargetEvery = 60 * time.Second
	minTripMeters = 500
	// maxTripMeters keeps the trip leg near sim.TripTarget: at the median
	// road factor, its road distance takes TripTarget at sim.MaxSpeed.
	maxTripMeters = sim.MaxSpeed * float64(sim.TripTarget/time.Second) / sim.PickupRoadFactor
	// A rider re-quotes from a new pickup until the quoted pickup ETA is
	// within maxPickupETA, and books the last quote after maxQuotes.
	maxPickupETA = 2 * sim.TripTarget
	maxQuotes    = 10
	pollEvery    = 2 * time.Second
	minIdle      = 1 * time.Second
	maxIdle      = 5 * time.Second
	errorBackoff = 3 * time.Second
	// giveUpAfter is well past any ride. The next booking says whether the
	// trip is still live, and the rider then waits for it again.
	giveUpAfter = 30 * time.Minute
	// maxBrowseInFlight bounds concurrent browse requests so a slow
	// trip-service sheds browse load instead of accumulating goroutines.
	maxBrowseInFlight = 64
	maxBodyBytes      = 1 << 20
	browseLogEvery    = 30 * time.Second
)

const (
	riderUsernamePrefix = "sim-rider-"
	betaEvery           = 3
)

// riderUUID is the Keycloak subject of rider n (1-based), as pinned by the
// chart's realm import, so ids match between direct and gateway modes.
func riderUUID(n int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
}

// Identity stamps a request with the identity of simulated rider riderIndex
// (0-based). An Apply error fails the request attempt.
type Identity interface {
	Apply(req *http.Request, riderIndex int) error
}

// invalidator is implemented by identities that cache credentials; it is
// called when a backend rejects the Authorization header value it was sent.
type invalidator interface {
	Invalidate(riderIndex int, rejectedAuthorization string)
}

// DirectIdentity sets the x-rider-id/x-rider-tier/x-rider-guest headers
// directly, for calling services without a gateway. The id is the rider's
// realm subject. Rider N (1-based) is beta when N is divisible by 3; no
// simulated rider is a guest.
type DirectIdentity struct{}

// Apply implements Identity.
func (DirectIdentity) Apply(req *http.Request, riderIndex int) error {
	n := riderIndex + 1
	tier := "standard"
	if n%betaEvery == 0 {
		tier = "beta"
	}
	httpx.WithRider(req, httpx.Rider{ID: riderUUID(n), Tier: tier})
	req.Header.Set(httpx.RiderGuestHeader, "false")
	return nil
}

// Config configures a Simulator. TripURL and QueryURL are required; every
// other zero value takes a default.
type Config struct {
	TripURL  string
	QueryURL string
	// BrowseQPS is the browsing quote rate; 0 disables browsing.
	BrowseQPS int
	// Riders is the simulated rider count (default 90).
	Riders   int
	HTTP     *http.Client
	Identity Identity
	Rand     *rand.Rand
	Now      func() time.Time
	// Sleep waits for d or until ctx is done, returning ctx's error then.
	Sleep func(ctx context.Context, d time.Duration) error
	// Tick returns a channel firing every d and a stop func.
	Tick func(d time.Duration) (<-chan time.Time, func())
}

// Simulator drives the simulated riders.
type Simulator struct {
	cfg  Config
	gate *gate
	// browseLog throttles browse failure logging.
	browseLog *throttle
	// readyLog throttles logging of riders not yet able to quote.
	readyLog *throttle
	// pollLog throttles logging of failed trip polls.
	pollLog *throttle
}

// New validates cfg, fills defaults and returns a Simulator.
func New(cfg Config) (*Simulator, error) {
	if cfg.TripURL == "" || cfg.QueryURL == "" {
		return nil, errors.New("riders: TripURL and QueryURL are required")
	}
	if cfg.BrowseQPS < 0 {
		return nil, fmt.Errorf("riders: BrowseQPS must be >= 0, got %d", cfg.BrowseQPS)
	}
	if cfg.Riders == 0 {
		cfg.Riders = defaultRiders
	}
	if cfg.Riders < 0 {
		return nil, fmt.Errorf("riders: Riders must be >= 0, got %d", cfg.Riders)
	}
	if cfg.HTTP == nil {
		cfg.HTTP = httpx.Client()
	}
	if cfg.Identity == nil {
		cfg.Identity = DirectIdentity{}
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepCtx
	}
	if cfg.Tick == nil {
		cfg.Tick = realTick
	}
	return &Simulator{
		cfg:       cfg,
		gate:      newGate(),
		browseLog: &throttle{now: cfg.Now, every: browseLogEvery},
		readyLog:  &throttle{now: cfg.Now, every: browseLogEvery},
		pollLog:   &throttle{now: cfg.Now, every: browseLogEvery},
	}, nil
}

// ParseBrowseQPS parses the BROWSE_QPS value: empty means the default of 20,
// otherwise it must be an integer of 0 or more.
func ParseBrowseQPS(v string) (int, error) {
	if v == "" {
		return defaultBrowseQPS, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("riders: BROWSE_QPS: %w", err)
	}
	if n < 0 {
		return 0, fmt.Errorf("riders: BROWSE_QPS must be >= 0, got %d", n)
	}
	return n, nil
}

// Run starts the riders and the browse traffic and blocks until ctx is done.
func (s *Simulator) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	spawn := func(f func(*rand.Rand)) {
		// Each goroutine gets its own source: *rand.Rand is not safe for
		// concurrent use.
		rng := rand.New(rand.NewSource(s.cfg.Rand.Int63()))
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(rng)
		}()
	}

	s.gate.setTarget(minActive + s.cfg.Rand.Intn(maxActive-minActive+1))
	spawn(func(rng *rand.Rand) { s.retarget(ctx, rng) })
	for i := range s.cfg.Riders {
		spawn(func(rng *rand.Rand) { s.runRider(ctx, i, rng) })
	}
	if s.cfg.BrowseQPS > 0 {
		spawn(func(rng *rand.Rand) { s.browse(ctx, rng) })
	}
	wg.Wait()
	return nil
}

// retarget re-picks the active trip target periodically.
func (s *Simulator) retarget(ctx context.Context, rng *rand.Rand) {
	for s.cfg.Sleep(ctx, retargetEvery) == nil {
		s.gate.setTarget(minActive + rng.Intn(maxActive-minActive+1))
	}
}

// runRider loops one rider through its ride cycle until ctx is done.
func (s *Simulator) runRider(ctx context.Context, idx int, rng *rand.Rand) {
	// The stagger starts once the rider can quote: riders that wait out a
	// fresh install's start-up would otherwise all retry in step and book
	// in waves.
	if s.awaitReady(ctx, idx, rng) != nil {
		return
	}
	if s.cfg.Sleep(ctx, time.Duration(rng.Int63n(int64(startSpread)))) != nil {
		return
	}
	for ctx.Err() == nil {
		if s.gate.acquire(ctx) != nil {
			return
		}
		err := s.ride(ctx, idx, rng)
		s.gate.release()

		pause := minIdle + time.Duration(rng.Int63n(int64(maxIdle-minIdle)))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("rider-simulator: rider %d: %v", idx+1, err)
			pause = errorBackoff + time.Duration(rng.Int63n(int64(errorBackoff)))
		}
		if s.cfg.Sleep(ctx, pause) != nil {
			return
		}
	}
}

// awaitReady returns once rider idx gets a quote, which also needs its
// token, retrying after errorBackoff to 2x errorBackoff.
func (s *Simulator) awaitReady(ctx context.Context, idx int, rng *rand.Rand) error {
	for {
		pickup, dropoff := pickPair(rng)
		status, _, err := s.post(ctx, idx, s.cfg.TripURL+"/quotes", api.QuoteRequest{Pickup: pickup, Dropoff: dropoff}, "")
		if err == nil && status == http.StatusOK {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			err = fmt.Errorf("status %d", status)
		}
		if s.readyLog.allow() {
			log.Printf("rider-simulator: waiting for a first quote: %v", err)
		}
		if err := s.cfg.Sleep(ctx, errorBackoff+time.Duration(rng.Int63n(int64(errorBackoff)))); err != nil {
			return err
		}
	}
}

type tripRef struct {
	ID    string        `json:"id"`
	State api.TripState `json:"state"`
}

// conflictResponse is trip-service's 409 body: the shared error plus the
// trip already holding the rider's reservation.
type conflictResponse struct {
	httpx.ErrorBody
	Trip *tripRef `json:"trip"`
}

type riderView struct {
	Trip *tripRef `json:"trip"`
}

// ride runs one quote, book and wait cycle. It returns nil when the cycle
// ended normally or the wait was given up.
func (s *Simulator) ride(ctx context.Context, idx int, rng *rand.Rand) error {
	q, err := s.quote(ctx, idx, rng)
	if err != nil {
		return err
	}

	id, err := uuid.NewRandomFromReader(rng)
	if err != nil {
		return fmt.Errorf("new trip id: %w", err)
	}
	tripID := id.String()
	status, body, err := s.post(ctx, idx, s.cfg.TripURL+"/rides", api.BookRequest{TripID: tripID, QuoteToken: q.QuoteToken}, "")
	if err != nil {
		return fmt.Errorf("book: %w", err)
	}
	switch status {
	case http.StatusOK:
	case http.StatusConflict:
		var c conflictResponse
		if err := json.Unmarshal(body, &c); err != nil || c.Error.Code != "ride_active" {
			return fmt.Errorf("book: unexpected 409: %s", body)
		}
		if c.Trip != nil && c.Trip.ID != "" {
			tripID = c.Trip.ID
		} else if tripID, err = s.currentTripID(ctx, idx); err != nil {
			return fmt.Errorf("book: find active trip: %w", err)
		}
	default:
		return fmt.Errorf("book: status %d", status)
	}
	return s.waitTerminal(ctx, idx, tripID)
}

// quote quotes fresh pairs until one's pickup ETA is within maxPickupETA,
// keeping the pickup leg no longer than the trip leg, and returns the last
// quote after maxQuotes tries.
func (s *Simulator) quote(ctx context.Context, idx int, rng *rand.Rand) (api.QuoteResponse, error) {
	var q api.QuoteResponse
	for range maxQuotes {
		pickup, dropoff := pickPair(rng)
		status, body, err := s.post(ctx, idx, s.cfg.TripURL+"/quotes", api.QuoteRequest{Pickup: pickup, Dropoff: dropoff}, "")
		if err != nil {
			return q, fmt.Errorf("quote: %w", err)
		}
		if status != http.StatusOK {
			return q, fmt.Errorf("quote: status %d", status)
		}
		q = api.QuoteResponse{}
		if err := json.Unmarshal(body, &q); err != nil {
			return q, fmt.Errorf("quote: decode: %w", err)
		}
		if q.PickupEtaSeconds != nil && time.Duration(*q.PickupEtaSeconds)*time.Second <= maxPickupETA {
			break
		}
	}
	return q, nil
}

// currentTripID returns the id of the rider's most recent trip.
func (s *Simulator) currentTripID(ctx context.Context, idx int) (string, error) {
	t, err := s.myTrip(ctx, idx)
	if err != nil {
		return "", err
	}
	if t == nil {
		return "", errors.New("no trip found")
	}
	return t.ID, nil
}

// myTrip returns the rider's most recent trip, nil when it has none.
func (s *Simulator) myTrip(ctx context.Context, idx int) (*tripRef, error) {
	status, body, err := s.do(ctx, idx, http.MethodGet, s.cfg.QueryURL+"/me/trip", nil, "")
	if err != nil {
		return nil, fmt.Errorf("get /me/trip: %w", err)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("get /me/trip: status %d", status)
	}
	var v riderView
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, fmt.Errorf("get /me/trip: decode: %w", err)
	}
	return v.Trip, nil
}

// waitTerminal polls until trip tripID is terminal, or gives up after
// giveUpAfter. A failed poll is retried: the trip goes on while
// query-service restarts, and leaving it would let another rider book in
// its place.
func (s *Simulator) waitTerminal(ctx context.Context, idx int, tripID string) error {
	deadline := s.cfg.Now().Add(giveUpAfter)
	for {
		t, err := s.myTrip(ctx, idx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil && s.pollLog.allow() {
			log.Printf("rider-simulator: rider %d: %v; retrying", idx+1, err)
		}
		if t != nil && t.ID == tripID && t.State.Terminal() {
			return nil
		}
		if !s.cfg.Now().Before(deadline) {
			log.Printf("rider-simulator: rider %d: gave up waiting for trip %s", idx+1, tripID)
			return nil
		}
		if err := s.cfg.Sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

// pickPair draws a pickup and drop-off between minTripMeters and
// maxTripMeters apart.
func pickPair(rng *rand.Rand) (events.Place, events.Place) {
	pickup := geo.RandomPoint(rng)
	for {
		dropoff := geo.RandomPoint(rng)
		if d := geo.HaversineMeters(pickup, dropoff); d >= minTripMeters && d <= maxTripMeters {
			return pickup, dropoff
		}
	}
}

// browse sends unsampled quote traffic at BrowseQPS until ctx is done.
func (s *Simulator) browse(ctx context.Context, rng *rand.Rand) {
	ticks, stop := s.cfg.Tick(max(time.Second/time.Duration(s.cfg.BrowseQPS), time.Nanosecond))
	defer stop()
	inFlight := make(chan struct{}, maxBrowseInFlight)
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		idx := rng.Intn(s.cfg.Riders)
		pickup, dropoff := pickPair(rng)
		tp := traceparent(rng)
		select {
		case inFlight <- struct{}{}:
		default:
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-inFlight }()
			status, _, err := s.post(ctx, idx, s.cfg.TripURL+"/quotes", api.QuoteRequest{Pickup: pickup, Dropoff: dropoff}, tp)
			if err == nil && status != http.StatusOK {
				err = fmt.Errorf("status %d", status)
			}
			if err != nil && ctx.Err() == nil && s.browseLog.allow() {
				log.Printf("rider-simulator: browse quote failed: %v", err)
			}
		}()
	}
}

// traceparent returns a W3C traceparent with random non-zero ids and the
// sampled flag cleared, so the mesh never samples browsing traffic.
func traceparent(rng *rand.Rand) string {
	return fmt.Sprintf("00-%016x%016x-%016x-00", nonZero(rng), nonZero(rng), nonZero(rng))
}

func nonZero(rng *rand.Rand) uint64 {
	for {
		if v := rng.Uint64(); v != 0 {
			return v
		}
	}
}

// post sends a JSON POST on behalf of rider idx.
func (s *Simulator) post(ctx context.Context, idx int, url string, payload any, traceparent string) (int, []byte, error) {
	b, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode request: %w", err)
	}
	return s.do(ctx, idx, http.MethodPost, url, b, traceparent)
}

// do sends a request on behalf of rider idx and returns the status and body.
func (s *Simulator) do(ctx context.Context, idx int, method, url string, body []byte, traceparent string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if traceparent != "" {
		req.Header.Set("traceparent", traceparent)
	}
	if err := s.cfg.Identity.Apply(req, idx); err != nil {
		return 0, nil, fmt.Errorf("apply identity: %w", err)
	}
	resp, err := s.cfg.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	if inv, ok := s.cfg.Identity.(invalidator); ok && resp.StatusCode == http.StatusUnauthorized {
		inv.Invalidate(idx, req.Header.Get("Authorization"))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("read response: %w", err)
	}
	return resp.StatusCode, b, nil
}

// gate caps how many riders are active at once. Active runs from acquire to
// release; the cap is a target that moves within [minActive, maxActive].
type gate struct {
	mu     sync.Mutex
	active int
	target int
	// wake is closed and replaced whenever capacity may have opened up.
	wake chan struct{}
}

func newGate() *gate { return &gate{wake: make(chan struct{})} }

func (g *gate) wakeAll() {
	close(g.wake)
	g.wake = make(chan struct{})
}

func (g *gate) setTarget(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.target = n
	g.wakeAll()
}

// acquire blocks until a slot is free or ctx is done.
func (g *gate) acquire(ctx context.Context) error {
	for {
		g.mu.Lock()
		if g.active < g.target {
			g.active++
			g.mu.Unlock()
			return nil
		}
		wake := g.wake
		g.mu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (g *gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active--
	g.wakeAll()
}

// throttle allows at most one event per interval.
type throttle struct {
	mu    sync.Mutex
	now   func() time.Time
	every time.Duration
	last  time.Time
}

func (t *throttle) allow() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := t.now(); t.last.IsZero() || n.Sub(t.last) >= t.every {
		t.last = n
		return true
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func realTick(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}
