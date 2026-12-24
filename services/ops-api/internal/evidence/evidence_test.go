package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/services/ops-api/internal/prom"
)

var t0 = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

type published struct {
	name string
	v    any
}

type recordingFeed struct{ got []published }

func (f *recordingFeed) Publish(name string, v any) { f.got = append(f.got, published{name, v}) }

func newAgg() (*Aggregator, *recordingFeed) {
	f := &recordingFeed{}
	return New(f), f
}

func envelope(t *testing.T, tripID, typ string, data any, at time.Time) events.Envelope {
	t.Helper()
	e, err := events.New(tripID, 1, typ, data, at)
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	return e
}

func request(t *testing.T, a *Aggregator, tripID, riderID string, guest bool, at time.Time) {
	t.Helper()
	e := envelope(t, tripID, events.RideRequested, events.RideRequestedData{RiderID: riderID, Guest: guest}, at)
	a.ride(at, e, at, "", true)
}

func advance(t *testing.T, a *Aggregator, tripID string, at time.Time, types ...string) {
	t.Helper()
	for _, typ := range types {
		a.ride(at, envelope(t, tripID, typ, struct{}{}, at), at, "", true)
	}
}

// TestQuoteSplitWindow checks that quotes split by version and tier, and
// quotes older than 60 s drop out.
func TestQuoteSplitWindow(t *testing.T) {
	a, _ := newAgg()
	a.quote(t0, t0, QuoteEvent{Version: "v1", Tier: "standard"})
	a.quote(t0.Add(30*time.Second), t0.Add(30*time.Second), QuoteEvent{Version: "v2", Tier: "beta"})
	a.quote(t0.Add(30*time.Second), t0.Add(30*time.Second), QuoteEvent{Version: "v2", Tier: "standard"})

	v := a.Snapshot(t0.Add(45 * time.Second))
	if got := v.Scenarios.Quotes; got != (VersionCounts{V1: 1, V2: 2}) {
		t.Errorf("quotes at 45s = %+v, want v1=1 v2=2", got)
	}
	want := QuotesByTier{Standard: VersionCounts{V1: 1, V2: 1}, Beta: VersionCounts{V2: 1}}
	if got := v.Scenarios.QuotesByTier; got != want {
		t.Errorf("quotesByTier at 45s = %+v, want %+v", got, want)
	}

	v = a.Snapshot(t0.Add(61 * time.Second))
	if got := v.Scenarios.Quotes; got != (VersionCounts{V2: 2}) {
		t.Errorf("quotes at 61s = %+v, want the first quote gone", got)
	}
	if got := a.Snapshot(t0.Add(91 * time.Second)).Scenarios.Quotes; got != (VersionCounts{}) {
		t.Errorf("quotes at 91s = %+v, want none", got)
	}
}

// TestSearchingCountsRequestedOlderThan10s checks that only trips still
// waiting for a driver past 10 s count as searching, while every unended
// trip counts as active.
func TestSearchingCountsRequestedOlderThan10s(t *testing.T) {
	a, _ := newAgg()
	request(t, a, "old", "r1", false, t0)
	request(t, a, "fresh", "r2", false, t0.Add(5*time.Second))
	request(t, a, "assigned", "r3", false, t0)
	advance(t, a, "assigned", t0.Add(time.Second), events.DriverAssigned)
	request(t, a, "gave-up", "r4", false, t0)
	advance(t, a, "gave-up", t0.Add(time.Second), events.NoDriverFound)

	v := a.Snapshot(t0.Add(12 * time.Second))
	if v.Scenarios.Matching.Searching != 1 {
		t.Errorf("searching = %d, want 1 (only the 12 s old request)", v.Scenarios.Matching.Searching)
	}
	if v.Counters.ActiveTrips != 3 {
		t.Errorf("activeTrips = %d, want 3", v.Counters.ActiveTrips)
	}
	if v.Tiles.TripsPerMinute != 4 {
		t.Errorf("tripsPerMinute = %d, want 4", v.Tiles.TripsPerMinute)
	}
}

// TestTimeToMatchP50FromRequestToAssign checks that time to match is the
// rider-visible RideRequested to DriverAssigned time, so retries count.
func TestTimeToMatchP50FromRequestToAssign(t *testing.T) {
	a, _ := newAgg()
	request(t, a, "slow", "r1", false, t0)
	advance(t, a, "slow", t0.Add(12*time.Second), events.DriverAssigned)
	m := a.Snapshot(t0.Add(12 * time.Second)).Scenarios.Matching
	if m.TimeToMatchP50Ms == nil || *m.TimeToMatchP50Ms != 12000 {
		t.Fatalf("timeToMatchP50Ms = %v, want 12000", m.TimeToMatchP50Ms)
	}

	for i, d := range []time.Duration{time.Second, 2 * time.Second} {
		id := fmt.Sprintf("fast-%d", i)
		request(t, a, id, "r2", false, t0.Add(20*time.Second))
		advance(t, a, id, t0.Add(20*time.Second+d), events.DriverAssigned)
	}
	// A repeated assignment of an already assigned trip is not a new match.
	advance(t, a, "slow", t0.Add(30*time.Second), events.DriverAssigned)
	m = a.Snapshot(t0.Add(30 * time.Second)).Scenarios.Matching
	if m.TimeToMatchP50Ms == nil || *m.TimeToMatchP50Ms != 2000 {
		t.Errorf("timeToMatchP50Ms = %v, want the median 2000 of 1000, 2000, 12000", m.TimeToMatchP50Ms)
	}
	if m := a.Snapshot(t0.Add(2 * time.Minute)).Scenarios.Matching; m.TimeToMatchP50Ms != nil {
		t.Errorf("timeToMatchP50Ms after the window = %v, want null", *m.TimeToMatchP50Ms)
	}
}

// TestMatchSuccessRateFromAttempts checks that failures and the success
// rate count ops.match attempts, ignoring none and settled.
func TestMatchSuccessRateFromAttempts(t *testing.T) {
	a, _ := newAgg()
	for _, outcome := range []string{MatchAssigned, MatchAssigned, MatchAssigned, MatchFailed, "none", "settled"} {
		a.match(t0, t0, MatchEvent{Outcome: outcome})
	}
	m := a.Snapshot(t0).Scenarios.Matching
	if m.MatchFailuresPerMinute != 1 {
		t.Errorf("matchFailuresPerMinute = %d, want 1", m.MatchFailuresPerMinute)
	}
	if m.MatchSuccessRate == nil || *m.MatchSuccessRate != 0.75 {
		t.Errorf("matchSuccessRate = %v, want 0.75", m.MatchSuccessRate)
	}
	if empty := a.Snapshot(t0.Add(2 * time.Minute)).Scenarios.Matching; empty.MatchSuccessRate != nil {
		t.Errorf("empty window success rate = %v, want null", *empty.MatchSuccessRate)
	}
}

// TestPromQueriesUseCanonicalService checks that waypoint queries filter on
// the waypoint reporter and never on destination_service_name, which an
// HTTPRoute rewrites, and that the mirror count reads the matching-v2
// cluster.
func TestPromQueriesUseCanonicalService(t *testing.T) {
	for _, q := range []string{query4xx, query5xx} {
		if !strings.Contains(q, `reporter="waypoint"`) {
			t.Errorf("%s: want reporter=\"waypoint\"", q)
		}
		if strings.Contains(q, "destination_service_name") {
			t.Errorf("%s: must not filter on destination_service_name", q)
		}
	}
	if !strings.Contains(queryMirrored, `envoy_cluster_upstream_rq_total{cluster_name=~"inbound-vip\\|80\\|http\\|matching-v2\\.`) {
		t.Errorf("%s: want the waypoint's matching-v2 cluster", queryMirrored)
	}
}

type fakeQuerier map[string]any // query -> []prom.Sample or error

func (f fakeQuerier) Query(_ context.Context, q string) ([]prom.Sample, error) {
	switch r := f[q].(type) {
	case error:
		return nil, r
	case []prom.Sample:
		return r, nil
	}
	return nil, nil
}

// TestQueryPromNullsMissingData checks that failed queries, empty results
// and NaN all leave their fields null, while other fields still resolve.
func TestQueryPromNullsMissingData(t *testing.T) {
	q := fakeQuerier{
		queryETAP50: []prom.Sample{
			{Labels: map[string]string{"version": "v1"}, Value: 42},
			{Labels: map[string]string{"version": "v2"}, Value: math.NaN()},
		},
		queryMirrored: errors.New("boom"),
		query4xx:      []prom.Sample{{Value: 6}},
	}
	v, err := queryProm(context.Background(), q)
	if err == nil {
		t.Error("queryProm error = nil, want the failed query reported")
	}
	if v.etaV1 == nil || *v.etaV1 != 42 || v.etaV2 != nil {
		t.Errorf("eta = %v/%v, want 42/null", v.etaV1, v.etaV2)
	}
	if v.mirrored != nil || v.retries != nil || v.ejections != nil || v.http5xx != nil {
		t.Errorf("failed or empty queries resolved: %+v", v)
	}
	if v.http4xx == nil || *v.http4xx != 6 {
		t.Errorf("http4xx = %v, want 6", v.http4xx)
	}

	a, _ := newAgg()
	a.setProm(v)
	body, err := json.Marshal(a.Snapshot(t0))
	if err != nil {
		t.Fatalf("marshal view: %v", err)
	}
	if !strings.Contains(string(body), `"etaP50Seconds":{"v1":42,"v2":null},"mirroredPerMinute":null`) {
		t.Errorf("view JSON = %s, want nulls for missing metrics", body)
	}
}

// TestRidesFeedRelaysLiveEventsOnly checks that backlog events build state
// without reaching the feed, and live ones carry the trip's guest flag and,
// on RideRequested only, the trace id.
func TestRidesFeedRelaysLiveEventsOnly(t *testing.T) {
	a, f := newAgg()
	req := envelope(t, "t1", events.RideRequested, events.RideRequestedData{RiderID: "r1", Guest: true}, t0)
	a.ride(t0, req, t0, "trace-1", false)
	if len(f.got) != 0 {
		t.Fatalf("backlog event relayed: %+v", f.got)
	}
	pay := envelope(t, "t1", events.PaymentCaptured, events.PaymentCapturedData{}, t0)
	a.ride(t0, pay, t0, "trace-2", true)
	if len(f.got) != 1 {
		t.Fatalf("relayed %d events, want 1", len(f.got))
	}
	got := f.got[0].v.(DomainEvent)
	want := DomainEvent{Type: events.PaymentCaptured, TripID: "t1", Guest: true, At: t0}
	if f.got[0].name != FeedDomain || got != want {
		t.Errorf("relayed %s %+v, want domain %+v", f.got[0].name, got, want)
	}

	a.ride(t0, envelope(t, "t2", events.RideRequested, events.RideRequestedData{}, t0), t0, "trace-3", true)
	if got := f.got[1].v.(DomainEvent).TraceID; got != "trace-3" {
		t.Errorf("RideRequested traceId = %q, want trace-3", got)
	}
	if v := a.Snapshot(t0); v.Scenarios.Egress.CapturesPerMinute != 1 || v.Counters.EventsPerSecond != 3.0/60 {
		t.Errorf("captures %d, events/s %v; want 1 and 3/60", v.Scenarios.Egress.CapturesPerMinute, v.Counters.EventsPerSecond)
	}
}

// TestOpsRelaysProbeStepAndReplay checks that probe, step and replay
// messages reach both the feed and the evidence.
func TestOpsRelaysProbeStepAndReplay(t *testing.T) {
	a, f := newAgg()
	msgs := []struct {
		subject string
		v       any
	}{
		{ProbeSubject, api.ProbeResult{Probe: "exfil", Outcome: api.ProbeDenied, Detail: "403 RBAC: access denied", At: t0}},
		{ProbeSubject, api.ProbeResult{Probe: "nats-dump", Outcome: api.ProbeAllowed, At: t0}},
		{StepSubject, StepEvent{Scenario: "replay", Step: 1, Label: "Kill query service", At: t0}},
		{ReplaySubject, map[string]any{"replayed": 10, "total": 12, "durationMs": 340, "pod": "q-1"}},
	}
	for _, m := range msgs {
		data, err := json.Marshal(m.v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := a.ops(t0, m.subject, data, t0); err != nil {
			t.Fatalf("ops(%s): %v", m.subject, err)
		}
	}
	var names []string
	for _, p := range f.got {
		names = append(names, p.name)
	}
	if strings.Join(names, ",") != "probe,probe,step,replay" {
		t.Errorf("feed events = %v, want probe,probe,step,replay", names)
	}
	v := a.Snapshot(t0)
	if e := v.Scenarios.Egress.Exfil; e == nil || e.Outcome != api.ProbeDenied {
		t.Errorf("egress.exfil = %+v, want the denied probe", e)
	}
	if len(v.Scenarios.Probes) != 2 {
		t.Errorf("probes = %+v, want both", v.Scenarios.Probes)
	}
	want := ReplayEvent{Replayed: 10, Total: 12, DurationMs: 340, Pod: "q-1", At: t0}
	if r := v.Scenarios.Replay.LastReplay; r == nil || *r != want {
		t.Errorf("lastReplay = %+v, want %+v", r, want)
	}
	if err := a.ops(t0, QuoteSubject, []byte("{"), t0); err == nil {
		t.Error("malformed quote: want an error")
	}
}

// TestDriversSkipsStale checks that drivers count only fresh positions.
func TestDriversSkipsStale(t *testing.T) {
	a, _ := newAgg()
	a.setDriver("fresh", t0)
	a.setDriver("stale", t0.Add(-time.Minute))
	a.setDriver("gone", t0)
	a.removeDriver("gone")
	if n := a.Snapshot(t0.Add(time.Second)).Counters.Drivers; n != 1 {
		t.Errorf("drivers = %d, want 1", n)
	}
}

func pod(ready string, deleting bool) unstructured.Unstructured {
	p := unstructured.Unstructured{Object: map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": ready}}},
	}}
	if deleting {
		now := metav1.Now()
		p.SetDeletionTimestamp(&now)
	}
	return p
}

// TestRebuilding checks that query-service counts as rebuilding with no
// pods, or any pod terminating or not Ready.
func TestRebuilding(t *testing.T) {
	cases := map[string]struct {
		pods []unstructured.Unstructured
		want bool
	}{
		"none":        {nil, true},
		"all ready":   {[]unstructured.Unstructured{pod("True", false), pod("True", false)}, false},
		"one unready": {[]unstructured.Unstructured{pod("True", false), pod("False", false)}, true},
		"terminating": {[]unstructured.Unstructured{pod("True", true)}, true},
	}
	for name, c := range cases {
		if got := rebuilding(c.pods); got != c.want {
			t.Errorf("%s: rebuilding = %v, want %v", name, got, c.want)
		}
	}
}

// TestRebuildingHeldAfterReplay checks that a rebuild no poll of the pods saw
// still shows for rebuildingHold after its replay, and no longer.
func TestRebuildingHeldAfterReplay(t *testing.T) {
	a, _ := newAgg()
	ready := false
	a.setRebuilding(&ready)
	a.replay(ReplayEvent{Replayed: 3, Total: 3, Pod: "query-service-a", At: t0})
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{{0, true}, {rebuildingHold - time.Millisecond, true}, {rebuildingHold, false}} {
		got := a.Snapshot(t0.Add(c.after)).Scenarios.Replay.Rebuilding
		if got == nil || *got != c.want {
			t.Errorf("%s after the replay: rebuilding = %v, want %v", c.after, got, c.want)
		}
	}
}

// TestPickProbeTripSkipsGuestsAndDemoRiders checks that only an
// in-progress trip of a simulated, non-guest rider is picked.
func TestPickProbeTripSkipsGuestsAndDemoRiders(t *testing.T) {
	a, _ := newAgg()
	now := t0
	a.Trips.Now = func() time.Time { return now }
	sim := simRiderPrefix + "000000000007"
	request(t, a, "demo", "00000000-0000-0000-0001-000000000001", false, now)
	request(t, a, "guest", sim, true, now)
	request(t, a, "waiting", sim, false, now)
	for _, id := range []string{"demo", "guest"} {
		advance(t, a, id, now, events.DriverAssigned, events.DriverArrived, events.TripStarted)
	}
	if id, ok := a.Trips.PickProbeTrip(); ok {
		t.Fatalf("PickProbeTrip = %s, want none", id)
	}
	request(t, a, "sim", sim, false, now)
	advance(t, a, "sim", now, events.DriverAssigned, events.DriverArrived, events.TripStarted)
	if id, ok := a.Trips.PickProbeTrip(); !ok || id != "sim" {
		t.Fatalf("PickProbeTrip = %q, %v; want sim", id, ok)
	}
	now = t0.Add(maxTripAge + time.Second)
	if id, ok := a.Trips.PickProbeTrip(); ok {
		t.Fatalf("PickProbeTrip = %s, want none past maxTripAge", id)
	}
}

// TestEndedTripsPruned checks that ended trips are forgotten after the
// retention, so the map does not grow over a 24 h replay.
func TestEndedTripsPruned(t *testing.T) {
	a, _ := newAgg()
	request(t, a, "done", "r1", true, t0)
	advance(t, a, "done", t0, events.RideCancelled)
	later := t0.Add(endedRetention + pruneEvery + time.Second)
	request(t, a, "next", "r2", false, later)
	a.Trips.mu.Lock()
	_, kept := a.Trips.byID["done"]
	a.Trips.mu.Unlock()
	if kept {
		t.Error("ended trip still tracked after retention")
	}
}

// TestReplayOncePerPod checks that a pod's repeated replay is relayed once
// and lastReplay is the most recent replica's.
func TestReplayOncePerPod(t *testing.T) {
	a, f := newAgg()
	a.replay(ReplayEvent{Replayed: 5, Total: 5, DurationMs: 9, Pod: "q-1", At: t0})
	a.replay(ReplayEvent{Replayed: 5, Total: 5, DurationMs: 9, Pod: "q-1", At: t0.Add(time.Second)})
	a.replay(ReplayEvent{Replayed: 5, Total: 5, DurationMs: 11, Pod: "q-2", At: t0.Add(2 * time.Second)})
	if len(f.got) != 2 {
		t.Fatalf("relayed %d replays, want one per pod", len(f.got))
	}
	if r := a.Snapshot(t0).Scenarios.Replay.LastReplay; r == nil || r.Pod != "q-2" {
		t.Errorf("lastReplay = %+v, want q-2's", r)
	}
}

// TestAbandonedTripsDropped checks that a trip still open after 30 min no
// longer counts, and is swept from the map.
func TestAbandonedTripsDropped(t *testing.T) {
	a, _ := newAgg()
	request(t, a, "stuck", simRiderPrefix+"000000000001", false, t0)
	advance(t, a, "stuck", t0, events.DriverAssigned, events.DriverArrived, events.TripStarted)
	later := t0.Add(maxTripAge + time.Minute)
	if v := a.Snapshot(later); v.Counters.ActiveTrips != 0 {
		t.Errorf("activeTrips = %d, want the abandoned trip excluded", v.Counters.ActiveTrips)
	}
	request(t, a, "next", "r2", false, later)
	a.Trips.mu.Lock()
	_, kept := a.Trips.byID["stuck"]
	a.Trips.mu.Unlock()
	if kept {
		t.Error("abandoned trip still tracked")
	}
}

// TestResetClearsEvidence checks that Reset forgets trips, windows, probes
// and replays, and keeps live driver state.
func TestResetClearsEvidence(t *testing.T) {
	a, _ := newAgg()
	request(t, a, "t1", "r1", false, t0)
	advance(t, a, "t1", t0.Add(time.Second), events.DriverAssigned)
	a.quote(t0, t0, QuoteEvent{Version: "v1", Tier: "standard"})
	a.match(t0, t0, MatchEvent{Outcome: MatchFailed})
	a.probe(api.ProbeResult{Probe: "exfil", Outcome: api.ProbeAllowed})
	a.replay(ReplayEvent{Replayed: 1, Total: 1, Pod: "q-1", At: t0})
	a.setDriver("d1", t0)

	a.Reset()
	v := a.Snapshot(t0.Add(time.Second))
	m := v.Scenarios.Matching
	if v.Counters.ActiveTrips != 0 || v.Counters.EventsPerSecond != 0 || v.Tiles.TripsPerMinute != 0 ||
		v.Scenarios.Quotes != (VersionCounts{}) || m.TimeToMatchP50Ms != nil || m.MatchFailuresPerMinute != 0 ||
		len(v.Scenarios.Probes) != 0 || v.Scenarios.Egress.Exfil != nil || v.Scenarios.Replay.LastReplay != nil {
		t.Errorf("after Reset = %+v, want empty evidence", v)
	}
	if v.Counters.Drivers != 0 {
		t.Errorf("drivers = %d, want none until the new fleet reports", v.Counters.Drivers)
	}
	if !a.LastTripEvent().IsZero() {
		t.Errorf("LastTripEvent = %v after Reset, want zero", a.LastTripEvent())
	}
	// A replay identical to one before the reset is relayed again.
	a.replay(ReplayEvent{Replayed: 1, Total: 1, Pod: "q-1", At: t0})
	if a.Snapshot(t0).Scenarios.Replay.LastReplay == nil {
		t.Error("replay after Reset not recorded")
	}
}

// TestLastTripEventIgnoresPayments checks that only trip events, not
// payments, count as trips flowing.
func TestLastTripEventIgnoresPayments(t *testing.T) {
	a, _ := newAgg()
	if !a.LastTripEvent().IsZero() {
		t.Fatal("LastTripEvent set before any event")
	}
	request(t, a, "t1", "r1", false, t0)
	advance(t, a, "t1", t0.Add(time.Second), events.DriverAssigned)
	advance(t, a, "t1", t0.Add(5*time.Second), events.PaymentCaptured)
	if got := a.LastTripEvent(); !got.Equal(t0.Add(time.Second)) {
		t.Fatalf("LastTripEvent = %v, want %v", got, t0.Add(time.Second))
	}
}
