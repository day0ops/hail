package saga_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/services/dispatch/internal/saga"
)

// fakeMatcher is a scripted saga.Matcher: each call pops the next result off
// results, recording the exclude list it was called with.
type fakeMatcher struct {
	results  []matchResult
	calls    int
	excludes [][]string
}

type matchResult struct {
	driverID string
	eta      int
	err      error
}

func (f *fakeMatcher) Match(_ context.Context, _ string, _ events.Place, exclude []string) (string, int, error) {
	f.excludes = append(f.excludes, append([]string(nil), exclude...))
	r := f.results[f.calls]
	f.calls++
	return r.driverID, r.eta, r.err
}

// fakeTrips is a scripted saga.Trips.
type fakeTrips struct {
	assignResults []assignResult
	assignCalls   int
	noDriverErr   error
	noDriverCalls int
}

type assignResult struct {
	busy bool
	err  error
}

func (f *fakeTrips) Assign(_ context.Context, _, _ string, _ int) (bool, error) {
	r := f.assignResults[f.assignCalls]
	f.assignCalls++
	return r.busy, r.err
}

func (f *fakeTrips) NoDriver(_ context.Context, _ string) error {
	f.noDriverCalls++
	return f.noDriverErr
}

func fixedClock(now time.Time) func() time.Time {
	return func() time.Time { return now }
}

func TestStep_AssignedOnFirstTry(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(2 * time.Second)

	matcher := &fakeMatcher{results: []matchResult{{driverID: "driver-1", eta: 300}}}
	trips := &fakeTrips{assignResults: []assignResult{{busy: false}}}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 1)

	if !out.Done || out.Result != saga.ResultAssigned {
		t.Fatalf("Step = %+v, want Done=true Result=%s", out, saga.ResultAssigned)
	}
}

func TestStep_MatcherError_RetriesWithCappedBackoff(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(time.Second)

	wantDelays := map[int]time.Duration{
		1: time.Second,
		2: 2 * time.Second,
		3: 4 * time.Second,
		4: 5 * time.Second,
	}
	for attempt, want := range wantDelays {
		matcher := &fakeMatcher{results: []matchResult{{err: errors.New("boom")}}}
		trips := &fakeTrips{}
		s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

		out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, attempt)
		if out.Done || out.Result != saga.ResultFailed {
			t.Fatalf("attempt %d: Step = %+v, want Done=false Result=%s", attempt, out, saga.ResultFailed)
		}
		if out.RetryAfter != want {
			t.Fatalf("attempt %d: RetryAfter = %v, want %v", attempt, out.RetryAfter, want)
		}
		if trips.assignCalls != 0 {
			t.Fatalf("attempt %d: trip-service was called despite matcher failure", attempt)
		}
	}
}

func TestStep_NoneBeforeDeadline_RetriesAfter3s(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(10 * time.Second)

	matcher := &fakeMatcher{results: []matchResult{{driverID: ""}}}
	trips := &fakeTrips{}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 1)

	if out.Done || out.Result != saga.ResultNone {
		t.Fatalf("Step = %+v, want Done=false Result=%s", out, saga.ResultNone)
	}
	if out.RetryAfter != 3*time.Second {
		t.Fatalf("RetryAfter = %v, want 3s", out.RetryAfter)
	}
	if trips.noDriverCalls != 0 {
		t.Fatalf("NoDriver called before the 30s no-candidate deadline")
	}
}

func TestStep_NoneAfter30s_CallsNoDriver(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(31 * time.Second)

	matcher := &fakeMatcher{results: []matchResult{{driverID: ""}}}
	trips := &fakeTrips{}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 3)

	if !out.Done || out.Result != saga.ResultNoDriver {
		t.Fatalf("Step = %+v, want Done=true Result=%s", out, saga.ResultNoDriver)
	}
	if trips.noDriverCalls != 1 {
		t.Fatalf("NoDriver calls = %d, want 1", trips.noDriverCalls)
	}
}

func TestStep_Busy_RetriesImmediatelyWithExclusion(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(2 * time.Second)

	matcher := &fakeMatcher{results: []matchResult{
		{driverID: "driver-busy", eta: 100},
		{driverID: "driver-free", eta: 200},
	}}
	trips := &fakeTrips{assignResults: []assignResult{
		{busy: true},
		{busy: false},
	}}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 1)

	if !out.Done || out.Result != saga.ResultAssigned {
		t.Fatalf("Step = %+v, want Done=true Result=%s", out, saga.ResultAssigned)
	}
	if out.RetryAfter != 0 {
		t.Fatalf("RetryAfter = %v, want 0 (immediate re-match within the delivery)", out.RetryAfter)
	}
	if matcher.calls != 2 {
		t.Fatalf("matcher calls = %d, want 2", matcher.calls)
	}
	if len(matcher.excludes) != 2 || len(matcher.excludes[1]) != 1 || matcher.excludes[1][0] != "driver-busy" {
		t.Fatalf("second match exclude = %v, want [driver-busy]", matcher.excludes)
	}
}

func TestStep_BusyRematchLimit_NaksWith1sDelay(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(2 * time.Second)

	var results []matchResult
	var assigns []assignResult
	for i := 0; i < 5; i++ {
		results = append(results, matchResult{driverID: "driver-busy", eta: 100})
		assigns = append(assigns, assignResult{busy: true})
	}
	matcher := &fakeMatcher{results: results}
	trips := &fakeTrips{assignResults: assigns}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 1)

	if out.Done {
		t.Fatalf("Step = %+v, want Done=false after the busy-rematch limit", out)
	}
	if out.RetryAfter != time.Second {
		t.Fatalf("RetryAfter = %v, want 1s", out.RetryAfter)
	}
	if matcher.calls != 5 {
		t.Fatalf("matcher calls = %d, want 5 (the busy-rematch limit)", matcher.calls)
	}
}

func TestStep_PastOverallDeadline_CallsNoDriverWithoutMatching(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(121 * time.Second)

	matcher := &fakeMatcher{}
	trips := &fakeTrips{}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 5)

	if !out.Done || out.Result != saga.ResultNoDriver {
		t.Fatalf("Step = %+v, want Done=true Result=%s", out, saga.ResultNoDriver)
	}
	if matcher.calls != 0 {
		t.Fatalf("matcher calls = %d, want 0 (deadline must skip matching entirely)", matcher.calls)
	}
	if trips.noDriverCalls != 1 {
		t.Fatalf("NoDriver calls = %d, want 1", trips.noDriverCalls)
	}
}

func TestStep_TripSettled_IsDoneWithoutRetry(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := requestedAt.Add(2 * time.Second)

	matcher := &fakeMatcher{results: []matchResult{{driverID: "driver-1", eta: 100}}}
	trips := &fakeTrips{assignResults: []assignResult{{err: saga.ErrTripSettled}}}
	s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(now)}

	out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 1)

	if !out.Done || out.Result != saga.ResultSettled {
		t.Fatalf("Step = %+v, want Done=true Result=%s", out, saga.ResultSettled)
	}
}

// TestStep_DeadlineEdges pins how the deadlines interact with failures: a
// matcher error is a transient failure even past the no-candidate deadline,
// and a failed no-driver call is retried with backoff instead of acked.
func TestStep_DeadlineEdges(t *testing.T) {
	requestedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		elapsed     time.Duration
		match       []matchResult
		noDriverErr error
		want        saga.Outcome
		wantNoDrive int
	}{
		{
			name:    "matcher error after 30s retries",
			elapsed: 45 * time.Second,
			match:   []matchResult{{err: errors.New("boom")}},
			want:    saga.Outcome{RetryAfter: 2 * time.Second, Result: saga.ResultFailed},
		},
		{
			name:        "no-driver failure after 30s backs off",
			elapsed:     31 * time.Second,
			match:       []matchResult{{driverID: ""}},
			noDriverErr: errors.New("trip-service down"),
			want:        saga.Outcome{RetryAfter: 2 * time.Second, Result: saga.ResultFailed},
			wantNoDrive: 1,
		},
		{
			name:        "no-driver failure past the overall deadline backs off",
			elapsed:     3 * time.Minute,
			noDriverErr: errors.New("trip-service down"),
			want:        saga.Outcome{RetryAfter: 2 * time.Second, Result: saga.ResultFailed},
			wantNoDrive: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			matcher := &fakeMatcher{results: c.match}
			trips := &fakeTrips{noDriverErr: c.noDriverErr}
			s := &saga.Saga{Matcher: matcher, Trips: trips, Clock: fixedClock(requestedAt.Add(c.elapsed))}

			out := s.Step(context.Background(), "trip-1", events.Place{}, requestedAt, 2)
			if out != c.want {
				t.Fatalf("Step = %+v, want %+v", out, c.want)
			}
			if trips.noDriverCalls != c.wantNoDrive {
				t.Fatalf("NoDriver calls = %d, want %d", trips.noDriverCalls, c.wantNoDrive)
			}
		})
	}
}
