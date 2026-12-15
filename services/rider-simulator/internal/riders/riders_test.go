package riders

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"
	"time"
)

const safety = 10 * time.Second

var traceparentRe = regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-00$`)

func fastSleep(ctx context.Context, _ time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Millisecond):
		return nil
	}
}

func neverTick(time.Duration) (<-chan time.Time, func()) { return nil, func() {} }

// start runs a simulator and returns a stop func and a channel closed when
// Run returns.
func start(t *testing.T, cfg Config) (stop func(), done <-chan struct{}) {
	t.Helper()
	if cfg.Rand == nil {
		cfg.Rand = rand.New(rand.NewSource(1))
	}
	if cfg.Sleep == nil {
		cfg.Sleep = fastSleep
	}
	if cfg.Tick == nil {
		cfg.Tick = neverTick
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := make(chan struct{})
	go func() {
		defer close(d)
		_ = s.Run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-d })
	return cancel, d
}

// await fails the test if cond is not signalled before the simulator stops
// by itself or the safety timeout passes.
func await(t *testing.T, what string, cond <-chan struct{}, done <-chan struct{}) {
	t.Helper()
	select {
	case <-cond:
	case <-done:
		t.Fatalf("simulator stopped before: %s", what)
	case <-time.After(safety):
		t.Fatalf("timed out waiting for: %s", what)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestDirectIdentity(t *testing.T) {
	cases := []struct {
		idx  int
		id   string
		tier string
	}{
		{0, "00000000-0000-0000-0000-000000000001", "standard"},
		{1, "00000000-0000-0000-0000-000000000002", "standard"},
		{2, "00000000-0000-0000-0000-000000000003", "beta"},
		{5, "00000000-0000-0000-0000-000000000006", "beta"},
		{19, "00000000-0000-0000-0000-000000000020", "standard"},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodGet, "http://x", nil)
		if err := (DirectIdentity{}).Apply(req, c.idx); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("x-rider-id"); got != c.id {
			t.Errorf("idx %d id = %q, want %q", c.idx, got, c.id)
		}
		if got := req.Header.Get("x-rider-tier"); got != c.tier {
			t.Errorf("idx %d tier = %q, want %q", c.idx, got, c.tier)
		}
		if got := req.Header.Get("x-rider-guest"); got != "false" {
			t.Errorf("idx %d guest = %q, want %q", c.idx, got, "false")
		}
	}
}

func TestParseBrowseQPS(t *testing.T) {
	ok := map[string]int{"": 20, "0": 0, "5": 5, "100": 100}
	for in, want := range ok {
		got, err := ParseBrowseQPS(in)
		if err != nil || got != want {
			t.Errorf("ParseBrowseQPS(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"-1", "abc", "1.5"} {
		if _, err := ParseBrowseQPS(in); err == nil {
			t.Errorf("ParseBrowseQPS(%q) succeeded, want error", in)
		}
	}
}

// TestActiveRidersNeverExceedFifteen measures concurrency at the fake
// servers: a rider is active from its quote until /me/trip reports its trip
// terminal. No trip ends until 10 riders have been active for holdFor, long
// enough for every one of the 20 riders to have started, so a simulator with
// no cap always reaches all 20.
func TestActiveRidersNeverExceedFifteen(t *testing.T) {
	const holdFor = 500 * time.Millisecond
	var (
		mu        sync.Mutex
		active    = map[string]string{} // rider -> trip
		polls     = map[string]int{}
		max       int
		heldSince time.Time
		bookings  int
		enough    = make(chan struct{})
	)
	released := func() bool { return !heldSince.IsZero() && time.Since(heldSince) >= holdFor }
	trip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rider := r.Header.Get("x-rider-id")
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/quotes":
			active[rider] = ""
			if len(active) > max {
				max = len(active)
			}
			if len(active) >= 10 && heldSince.IsZero() {
				heldSince = time.Now()
			}
			writeJSON(w, 200, map[string]any{"quoteToken": "q"})
		case "/rides":
			var body struct{ TripID string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			active[rider] = body.TripID
			bookings++
			if bookings == 60 {
				close(enough)
			}
			writeJSON(w, 200, map[string]any{"id": body.TripID})
		}
	}))
	defer trip.Close()
	query := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rider := r.Header.Get("x-rider-id")
		mu.Lock()
		defer mu.Unlock()
		id := active[rider]
		state := "Assigned"
		if released() {
			polls[id]++
			if polls[id] > 2 {
				state = "Completed"
				delete(active, rider)
			}
		}
		writeJSON(w, 200, map[string]any{"trip": map[string]any{"id": id, "state": state}})
	}))
	defer query.Close()

	_, done := start(t, Config{TripURL: trip.URL, QueryURL: query.URL})
	await(t, "60 bookings", enough, done)

	mu.Lock()
	defer mu.Unlock()
	if max > 15 {
		t.Fatalf("max concurrent active riders = %d, want <= 15", max)
	}
	if max < 10 {
		t.Fatalf("max concurrent active riders = %d, want >= 10", max)
	}
}

func TestBrowseQuotesCarryUnsampledTraceparent(t *testing.T) {
	const browses = 10
	var (
		mu     sync.Mutex
		browse []string
		bad    []string
		got    = make(chan struct{})
	)
	trip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/quotes" {
			if tp := r.Header.Get("traceparent"); tp != "" {
				browse = append(browse, tp)
				if len(browse) == browses {
					close(got)
				}
			}
		}
		writeJSON(w, 500, map[string]any{"error": map[string]string{"code": "x"}})
	}))
	defer trip.Close()
	query := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"trip": nil})
	}))
	defer query.Close()

	ticks := make(chan time.Time)
	tick := func(d time.Duration) (<-chan time.Time, func()) {
		if want := time.Second / 20; d != want {
			t.Errorf("tick interval = %v, want %v", d, want)
		}
		return ticks, func() {}
	}
	_, done := start(t, Config{TripURL: trip.URL, QueryURL: query.URL, BrowseQPS: 20, Tick: tick})
	for range browses {
		select {
		case ticks <- time.Now():
		case <-done:
			t.Fatal("simulator stopped before browse ticks were consumed")
		case <-time.After(safety):
			t.Fatal("browse loop did not consume tick")
		}
	}
	await(t, "browse quotes", got, done)

	mu.Lock()
	defer mu.Unlock()
	for _, tp := range browse {
		if !traceparentRe.MatchString(tp) {
			bad = append(bad, tp)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("traceparents not ending in -00 or malformed: %v", bad)
	}
	if fmt.Sprint(browse[0]) == fmt.Sprint(browse[1]) {
		t.Errorf("browse traceparents are not random: %v", browse[:2])
	}
}

// TestRideLoopCarriesNoTraceparent checks that with browsing off, no quote
// or booking a rider sends carries a traceparent, so the mesh decides on
// sampling for ride-loop traffic.
func TestRideLoopCarriesNoTraceparent(t *testing.T) {
	const want = 5
	var (
		mu       sync.Mutex
		traced   []string
		bookings int
		enough   = make(chan struct{})
	)
	trip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if tp := r.Header.Get("traceparent"); tp != "" {
			traced = append(traced, r.URL.Path+" "+tp)
		}
		switch r.URL.Path {
		case "/quotes":
			writeJSON(w, 200, map[string]any{"quoteToken": "q"})
		case "/rides":
			var body struct{ TripID string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if bookings++; bookings == want {
				close(enough)
			}
			writeJSON(w, 200, map[string]any{"id": body.TripID})
		}
	}))
	defer trip.Close()
	query := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"trip": nil})
	}))
	defer query.Close()

	_, done := start(t, Config{TripURL: trip.URL, QueryURL: query.URL, BrowseQPS: 0})
	await(t, "ride-loop bookings", enough, done)

	mu.Lock()
	defer mu.Unlock()
	if len(traced) > 0 {
		t.Fatalf("ride-loop requests carried traceparent: %v", traced)
	}
}

// TestRideActiveConflictWaitsForExistingTrip checks that after a 409
// ride_active the rider never books again until the existing trip is
// terminal.
func TestRideActiveConflictWaitsForExistingTrip(t *testing.T) {
	for _, withTrip := range []bool{true, false} {
		t.Run(fmt.Sprintf("trip_in_body=%v", withTrip), func(t *testing.T) {
			var (
				mu         sync.Mutex
				existing   = "existing-trip"
				polls      int
				terminal   bool
				conflicts  int
				bookedLate int
				rebooked   = make(chan struct{})
			)
			trip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/quotes":
					writeJSON(w, 200, map[string]any{"quoteToken": "q"})
				case "/rides":
					if !terminal {
						conflicts++
						body := map[string]any{"error": map[string]string{"code": "ride_active", "message": "m"}}
						if withTrip {
							body["trip"] = map[string]any{"id": existing, "state": "Assigned"}
						}
						writeJSON(w, 409, body)
						return
					}
					if conflicts == 0 {
						bookedLate++
					}
					select {
					case <-rebooked:
					default:
						close(rebooked)
					}
					writeJSON(w, 200, map[string]any{"id": "new"})
				}
			}))
			defer trip.Close()
			query := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				state := "Assigned"
				id := existing
				if polls++; polls > 5 {
					state = "Completed"
					terminal = true
				}
				if terminal && polls > 6 {
					id = "new"
					state = "Requested"
				}
				writeJSON(w, 200, map[string]any{"trip": map[string]any{"id": id, "state": state}})
			}))
			defer query.Close()

			_, done := start(t, Config{TripURL: trip.URL, QueryURL: query.URL, Riders: 1})
			await(t, "re-booking after the existing trip is terminal", rebooked, done)

			mu.Lock()
			defer mu.Unlock()
			if conflicts != 1 {
				t.Fatalf("booking attempts while existing trip active = %d, want exactly 1", conflicts)
			}
			if polls < 6 {
				t.Fatalf("polls = %d, want at least 6 before re-booking", polls)
			}
		})
	}
}

// TestGivesUpWaitingOnStuckTrip checks the wait on a trip that never
// terminates still ends, using an injected clock that jumps on every call.
func TestGivesUpWaitingOnStuckTrip(t *testing.T) {
	var (
		mu       sync.Mutex
		bookings int
		second   = make(chan struct{})
	)
	trip := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/quotes" {
			writeJSON(w, 200, map[string]any{"quoteToken": "q"})
			return
		}
		if bookings++; bookings == 2 {
			close(second)
		}
		var body struct{ TripID string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, 200, map[string]any{"id": body.TripID})
	}))
	defer trip.Close()
	query := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"trip": map[string]any{"id": "stuck", "state": "Assigned"}})
	}))
	defer query.Close()

	var clock sync.Mutex
	now := time.Unix(0, 0)
	_, done := start(t, Config{
		TripURL: trip.URL, QueryURL: query.URL, Riders: 1,
		Now: func() time.Time {
			clock.Lock()
			defer clock.Unlock()
			now = now.Add(time.Minute)
			return now
		},
	})
	await(t, "second booking after giving up", second, done)
}
