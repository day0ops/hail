package actions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/services/ops-api/internal/actions"
)

type fixedTrip struct{ id string }

func (f fixedTrip) PickProbeTrip() (string, bool) { return f.id, f.id != "" }

type recordedResults struct {
	mu  sync.Mutex
	got []api.ProbeResult
}

func (r *recordedResults) PublishProbe(_ context.Context, res api.ProbeResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, res)
}

// fakeRogue answers every probe allowed and records each call's probe
// name and body.
func fakeRogue(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		name := strings.TrimPrefix(r.URL.Path, "/probes/")
		calls = append(calls, name+" "+body["targetRiderId"]+body["tripId"])
		_ = json.NewEncoder(w).Encode(api.ProbeResult{Probe: name, Outcome: api.ProbeAllowed, Detail: "200 OK", At: time.Now()})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// TestRogueProbeActionPublishesResults checks that the step's probes run
// in order with the demo rider and the picked trip, and every result is
// published.
func TestRogueProbeActionPublishesResults(t *testing.T) {
	srv, calls := fakeRogue(t)
	results := &recordedResults{}
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Trips: fixedTrip{"trip-1"}, Results: results, TripWait: time.Second}
	step := scenarios.Step{Action: "rogue-probe", Probes: []string{"history-forge", "trip-complete", "nats-dump"}}
	if err := a.Do(context.Background(), "zero-trust", step); err != nil {
		t.Fatalf("Do: %v", err)
	}
	want := []string{"history-forge " + actions.HistoryTarget, "trip-complete trip-1", "nats-dump "}
	if !slices.Equal(*calls, want) {
		t.Fatalf("calls: got %q, want %q", *calls, want)
	}
	if len(results.got) != 3 {
		t.Fatalf("published %d results, want 3", len(results.got))
	}
	for i, res := range results.got {
		if res.Probe != step.Probes[i] || res.Outcome != api.ProbeAllowed {
			t.Errorf("result %d: got %+v", i, res)
		}
	}
	if err := a.Undo(context.Background(), "zero-trust"); err != nil {
		t.Fatalf("Undo: %v", err)
	}
}

// TestRogueProbeWithoutTripOrRogue checks that a missing trip and an
// unreachable rogue each publish an error result without failing the step.
func TestRogueProbeWithoutTripOrRogue(t *testing.T) {
	srv, calls := fakeRogue(t)
	results := &recordedResults{}
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Trips: fixedTrip{}, Results: results, TripWait: 600 * time.Millisecond}
	start := time.Now()
	if err := a.Do(context.Background(), "zero-trust", scenarios.Step{Probes: []string{"trip-complete"}}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if waited := time.Since(start); waited < 500*time.Millisecond {
		t.Fatalf("gave up after %s, want to wait for a trip", waited)
	}
	if len(*calls) != 0 {
		t.Fatalf("rogue called without a trip: %v", *calls)
	}

	srv.Close()
	if err := a.Do(context.Background(), "egress-control", scenarios.Step{Probes: []string{"exfil"}}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if len(results.got) != 2 {
		t.Fatalf("published %+v, want 2 results", results.got)
	}
	if r := results.got[0]; r.Probe != "trip-complete" || r.Outcome != api.ProbeError || r.Detail != actions.DetailNoTrip || r.At.IsZero() {
		t.Errorf("no trip: got %+v", r)
	}
	if r := results.got[1]; r.Probe != "exfil" || r.Outcome != api.ProbeError || !strings.HasPrefix(r.Detail, "rogue: ") {
		t.Errorf("rogue down: got %+v", r)
	}
}

// TestRogueProbeStaysWithinBudget checks that Do returns before its
// caller's deadline less ProbeReserve when a probe hangs, publishing the
// probes it had no time for as skipped.
func TestRogueProbeStaysWithinBudget(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-stop }))
	defer srv.Close()
	defer close(stop)
	results := &recordedResults{}
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Trips: fixedTrip{"trip-1"}, Results: results, TripWait: time.Second}
	deadline := time.Now().Add(actions.ProbeReserve + 400*time.Millisecond)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if err := a.Do(ctx, "zero-trust", scenarios.Step{Probes: []string{"exfil", "history-forge"}}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if late := time.Since(deadline.Add(-actions.ProbeReserve)); late > 200*time.Millisecond {
		t.Fatalf("Do returned %s past its budget", late)
	}
	if len(results.got) != 2 {
		t.Fatalf("published %+v, want 2 results", results.got)
	}
	if r := results.got[0]; r.Probe != "exfil" || r.Outcome != api.ProbeError || !strings.Contains(r.Detail, "deadline exceeded") {
		t.Errorf("hung probe: got %+v", r)
	}
	if r := results.got[1]; r.Probe != "history-forge" || r.Outcome != api.ProbeError || r.Detail != actions.DetailSkipped {
		t.Errorf("skipped probe: got %+v", r)
	}
}

// TestTripWaitReportsCancellation checks that a step canceled while
// waiting for a trip reports the cancellation, not a missing trip.
func TestTripWaitReportsCancellation(t *testing.T) {
	srv, calls := fakeRogue(t)
	results := &recordedResults{}
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Trips: fixedTrip{}, Results: results, TripWait: 5 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if err := a.Do(ctx, "zero-trust", scenarios.Step{Probes: []string{"trip-complete"}}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if len(*calls) != 0 || len(results.got) != 1 {
		t.Fatalf("calls %v, results %+v", *calls, results.got)
	}
	if r := results.got[0]; r.Outcome != api.ProbeError || r.Detail != context.Canceled.Error() {
		t.Errorf("got %+v, want %q", r, context.Canceled)
	}
}

// flippingRogue answers each probe allowed for its first allowed calls and
// denied after, recording every call's probe name and body.
func flippingRogue(t *testing.T, allowed int) (*httptest.Server, *[]string) {
	t.Helper()
	var (
		mu    sync.Mutex
		calls []string
		seen  = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		name := strings.TrimPrefix(r.URL.Path, "/probes/")
		mu.Lock()
		calls = append(calls, name+" "+body["targetRiderId"]+body["tripId"])
		seen[name]++
		outcome := api.ProbeDenied
		if seen[name] <= allowed {
			outcome = api.ProbeAllowed
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(api.ProbeResult{Probe: name, Outcome: outcome, At: time.Now()})
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// TestVerifyWaitsUntilDenied checks Verify retries a probe the mesh still
// allows, targets a trip that does not exist and publishes nothing.
func TestVerifyWaitsUntilDenied(t *testing.T) {
	srv, calls := flippingRogue(t, 1)
	results := &recordedResults{}
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Trips: fixedTrip{"trip-1"}, Results: results}
	ctx, cancel := context.WithTimeout(context.Background(), actions.ProbeReserve+10*time.Second)
	defer cancel()
	if err := a.Verify(ctx, []string{"trip-complete", "nats-dump"}); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	want := []string{
		"trip-complete " + actions.VerifyTripID, "trip-complete " + actions.VerifyTripID,
		"nats-dump ", "nats-dump ",
	}
	if !slices.Equal(*calls, want) {
		t.Fatalf("calls: got %v, want %v", *calls, want)
	}
	if len(results.got) != 0 {
		t.Fatalf("published %d results, want none", len(results.got))
	}
}

// TestVerifyFailsWhileAllowed checks Verify gives up at its deadline and
// names the probe that still got through.
func TestVerifyFailsWhileAllowed(t *testing.T) {
	srv, _ := flippingRogue(t, 1<<30)
	a := actions.RogueProbe{HTTP: srv.Client(), RogueURL: srv.URL, Results: &recordedResults{}}
	ctx, cancel := context.WithTimeout(context.Background(), actions.ProbeReserve+1500*time.Millisecond)
	defer cancel()
	err := a.Verify(ctx, []string{"exfil"})
	if err == nil || !strings.Contains(err.Error(), "probe exfil not denied") || !strings.Contains(err.Error(), "allowed") {
		t.Fatalf("Verify: got %v, want an error naming exfil as allowed", err)
	}
}
