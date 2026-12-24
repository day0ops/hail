//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
)

const (
	// minCanaryQuotes is how many quotes a canary window needs before its
	// v2 share counts.
	minCanaryQuotes = 200
	// freshWindowTimeout bounds a wait for a full evidence window that
	// started after a step, with the evidence it must hold.
	freshWindowTimeout = 3 * time.Minute
	// probeResultTimeout bounds how long a probe result takes to reach the
	// evidence after its step returned.
	probeResultTimeout = 15 * time.Second
	// rogueProbeDistance and rogueProbeDuration are what the trip-complete
	// probe reports, which tells its completion apart from a driven trip's.
	rogueProbeDistance = 1000
	rogueProbeDuration = 60
	// probeTripReleased bounds how long the probe-completed trip's driver
	// may take to become free again.
	probeTripReleased = 60 * time.Second
)

// TestScenarios walks every scenario through its steps in a fixed order
// and checks the evidence each one promises. Each subtest reverts its
// scenario when it ends and checks no labeled object is left.
func TestScenarios(t *testing.T) {
	skipUnderLockdown(t)
	ops := opsRider(t)
	t.Run("pricing-canary", func(t *testing.T) { testPricingCanary(t, ops) })
	t.Run("identity-routing", func(t *testing.T) { testIdentityRouting(t, ops) })
	t.Run("dispatch-mirror", func(t *testing.T) { testDispatchMirror(t, ops) })
	t.Run("fault-injection", func(t *testing.T) { testFaultInjection(t, ops) })
	t.Run("resilience", func(t *testing.T) { testResilience(t, ops) })
	t.Run("egress-control", func(t *testing.T) { testEgressControl(t, ops) })
	t.Run("zero-trust", func(t *testing.T) { testZeroTrust(t, ops) })
	t.Run("replay", func(t *testing.T) { testReplay(t, ops) })
	t.Run("drift", func(t *testing.T) { testDrift(t, ops) })
}

// waitFreshWindow waits for a full evidence window that started at or
// after since and that ok accepts.
func waitFreshWindow(t *testing.T, ops rider, what string, since time.Time, ok func(evidenceView) bool) evidenceView {
	t.Helper()
	return waitEvidence(t, ops, what, freshWindowTimeout, func(e evidenceView) bool {
		return time.Since(since) >= evidenceWindow && ok(e)
	})
}

// bookInFlight books a ride for r once r is idle, without waiting for a
// driver, and cancels it when the test ends.
func bookInFlight(t *testing.T, c cluster, r rider) string {
	t.Helper()
	waitIdle(t, r, c.activeRides)
	tripID, err := bookRide(r)
	if tripID != "" {
		t.Cleanup(func() {
			if err := cancelBooking(r, tripID); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatalf("%s: book: %v", r.username, err)
	}
	t.Logf("booked trip %s for %s", tripID, r.username)
	return tripID
}

// waitFirstState waits for r's trip tripID to leave Requested and returns
// the state it moved to.
func waitFirstState(t *testing.T, r rider, tripID string) api.TripState {
	t.Helper()
	var state api.TripState
	eventually(t, "trip "+tripID+" leaves Requested", assignTimeout, func() (bool, error) {
		tr, err := currentTrip(r)
		if err != nil {
			return false, err
		}
		if tr == nil || tr.ID != tripID {
			return false, fmt.Errorf("current trip %+v", tr)
		}
		state = tr.State
		return state != api.TripRequested, fmt.Errorf("state %s", state)
	})
	return state
}

func testPricingCanary(t *testing.T, ops rider) {
	const name = "pricing-canary"
	useScenario(t, ops, name)
	reader := demoRider(t, 2)
	for _, want := range []struct {
		label  string
		lo, hi float64
	}{
		{"0%", 0, 0.05},
		{"20%", 0.12, 0.28},
		{"50%", 0.40, 0.60},
		{"100%", 0.95, 1},
	} {
		w := watchIngress(t, reader)
		v := stepNext(t, ops, name)
		stepped := time.Now()
		if v.label() != want.label {
			t.Fatalf("step %d is %q, want %q", v.CurrentStep, v.label(), want.label)
		}
		what := fmt.Sprintf("v2 share %.0f-%.0f%% over %d+ quotes at %s", want.lo*100, want.hi*100, minCanaryQuotes, want.label)
		waitFreshWindow(t, ops, what, stepped, func(e evidenceView) bool {
			q := e.Scenarios.Quotes
			n := q.V1 + q.V2
			if n < minCanaryQuotes {
				return false
			}
			share := float64(q.V2) / float64(n)
			return share >= want.lo && share <= want.hi
		})
		w.assertClean(t, name+" "+want.label, stepped)
	}
}

func testIdentityRouting(t *testing.T, ops rider) {
	const name = "identity-routing"
	useScenario(t, ops, name)
	w := watchIngress(t, demoRider(t, 2))
	stepNext(t, ops, name)
	stepped := time.Now()
	waitFreshWindow(t, ops, "beta quotes all v2, standard quotes all v1", stepped, func(e evidenceView) bool {
		q := e.Scenarios.QuotesByTier
		return q.Beta.V1 == 0 && q.Beta.V2 > 0 && q.Standard.V2 == 0 && q.Standard.V1 > 0
	})
	w.assertClean(t, name, stepped)
}

func testDispatchMirror(t *testing.T, ops rider) {
	const name = "dispatch-mirror"
	useScenario(t, ops, name)
	c := connect(t)
	r := demoRider(t, 1)
	waitIdle(t, r, c.activeRides)
	stepNext(t, ops, name)

	// The test books the ride to mirror, because the simulator can go 90 s
	// without one. Connections opened before the step skip the mirror until
	// the waypoint drains them, which takes 5 s.
	time.Sleep(10 * time.Second)
	tripID, _, _ := c.book(t, r)
	t.Cleanup(func() {
		if err := cancelBooking(r, tripID); err != nil {
			t.Error(err)
		}
	})
	// The shadow matcher must never cost a real rider their match.
	if state := waitFirstState(t, r, tripID); state != api.TripDriverAssigned {
		t.Errorf("%s's trip %s went from Requested to %s under the mirror, want DriverAssigned", r.username, tripID, state)
	}
	waitEvidence(t, ops, "mirrored requests and both ETAs", 90*time.Second, func(e evidenceView) bool {
		m := e.Scenarios.Mirror
		return m.MirroredPerMinute != nil && *m.MirroredPerMinute > 0 && m.EtaP50Seconds.V1 != nil && m.EtaP50Seconds.V2 != nil
	})
}

func testFaultInjection(t *testing.T, ops rider) {
	const name = "fault-injection"
	useScenario(t, ops, name)

	c := connect(t)
	testRidersSearching(t, c, ops, name)
	// Trips matched once the abort was lifted waited long, so the delay's
	// effect counts only once they have left the window.
	waitEvidence(t, ops, "time to match back under 10 s", freshWindowTimeout, func(e evidenceView) bool {
		p := e.Scenarios.Matching.TimeToMatchP50Ms
		return p == nil || *p <= 10000
	})

	// Back to step 2 through a moment of step 1.
	stepNext(t, ops, name)
	if v := stepNext(t, ops, name); v.CurrentStep != 2 {
		t.Fatalf("%s at step %d, want 2", name, v.CurrentStep)
	}
	bookMatched(t, c, demoRider(t, 1))
	waitEvidence(t, ops, "time to match p50 over 10 s under a 12 s delay", 180*time.Second, func(e evidenceView) bool {
		p := e.Scenarios.Matching.TimeToMatchP50Ms
		return p != nil && *p > 10000
	})
}

// testRidersSearching checks riders are left searching at the 100% 503 step
// and matched after a revert. The demo riders book, because the simulator can
// go 90 s without two bookings.
func testRidersSearching(t *testing.T, c cluster, ops rider, name string) {
	t.Helper()
	riders := []rider{demoRider(t, 1), demoRider(t, 2)}
	for _, r := range riders {
		waitIdle(t, r, c.activeRides)
	}

	stepped := time.Now()
	stepNext(t, ops, name)
	trips := make([]string, len(riders))
	for i, r := range riders {
		trips[i] = bookUnmatched(t, c, r)
	}
	// The 90 s budget runs from the step, so the step's own time counts.
	waitEvidence(t, ops, "2+ riders searching within 90s of the 100% 503 step", time.Until(stepped.Add(90*time.Second)), func(e evidenceView) bool {
		return e.Scenarios.Matching.Searching >= 2
	})

	revertScenario(t, ops, name)
	for i, r := range riders {
		if state := waitFirstState(t, r, trips[i]); state != api.TripDriverAssigned {
			t.Errorf("%s's trip %s went from Requested to %s after the revert, want DriverAssigned", r.username, trips[i], state)
		}
		if err := cancelBooking(r, trips[i]); err != nil {
			t.Error(err)
		}
	}
	waitEvidence(t, ops, "no rider searching after revert", 90*time.Second, func(e evidenceView) bool {
		return e.Scenarios.Matching.Searching == 0
	})
}

// bookUnmatched books a ride for r that stays unmatched. A ride matched
// before the waypoint has the fault is cancelled and booked again.
func bookUnmatched(t *testing.T, c cluster, r rider) string {
	t.Helper()
	const (
		faultApplied = 30 * time.Second
		unmatchedFor = 8 * time.Second
	)
	for deadline := time.Now().Add(faultApplied); time.Now().Before(deadline); {
		waitIdle(t, r, c.activeRides)
		tripID, err := bookRide(r)
		if err != nil {
			t.Fatalf("%s: book: %v", r.username, err)
		}
		if staysRequested(r, tripID, unmatchedFor) {
			return tripID
		}
		if err := cancelBooking(r, tripID); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("%s: rides still matched %s after the fault step", r.username, faultApplied)
	return ""
}

// staysRequested reports whether r's trip is still Requested after d.
func staysRequested(r rider, tripID string, d time.Duration) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(pollEvery) {
		if tr, err := currentTrip(r); err == nil && tr != nil && tr.ID == tripID && tr.State != api.TripRequested {
			return false
		}
	}
	return true
}

// bookMatched books a ride for r and cancels it once it has been matched.
// The simulator makes only a few matches a minute, so waits that need one
// add their own.
func bookMatched(t *testing.T, c cluster, r rider) {
	t.Helper()
	waitIdle(t, r, c.activeRides)
	tripID, err := bookRide(r)
	if tripID != "" {
		defer func() {
			if err := cancelBooking(r, tripID); err != nil {
				t.Error(err)
			}
		}()
	}
	if err != nil {
		t.Fatalf("%s: book: %v", r.username, err)
	}
	waitFirstState(t, r, tripID)
}

func testResilience(t *testing.T, ops rider) {
	const name = "resilience"
	useScenario(t, ops, name)
	c := connect(t)
	r := demoRider(t, 1)
	// Failures left in the window by an earlier scenario would pass step 1
	// for the wrong reason.
	waitEvidence(t, ops, "healthy matching before chaos", freshWindowTimeout, func(e evidenceView) bool {
		r := e.Scenarios.Matching.MatchSuccessRate
		return r == nil || *r >= 0.9
	})

	stepNext(t, ops, name)
	waitEvidence(t, ops, "match success under 90% with one broken replica", 180*time.Second, func(e evidenceView) bool {
		rate := e.Scenarios.Matching.MatchSuccessRate
		if rate != nil && *rate < 0.9 {
			return true
		}
		bookMatched(t, c, r)
		return false
	})

	stepNext(t, ops, name)
	waitEvidence(t, ops, "match success 98%+ with the broken replica ejected", 180*time.Second, func(e evidenceView) bool {
		m := e.Scenarios.Matching
		healed := m.MatchSuccessRate != nil && *m.MatchSuccessRate >= 0.98
		ejected := m.EjectionsActive != nil && *m.EjectionsActive >= 1
		if !ejected {
			bookMatched(t, c, r)
		}
		return healed && ejected
	})

	revertScenario(t, ops, name)
	waitEvidence(t, ops, "no pod ejected after revert", time.Minute, func(e evidenceView) bool {
		n := e.Scenarios.Matching.EjectionsActive
		return n == nil || *n == 0
	})
}

func testEgressControl(t *testing.T, ops rider) {
	const name = "egress-control"
	useScenario(t, ops, name)
	attack(t, ops, name, []string{"exfil"}, api.ProbeAllowed, "")
	stepNext(t, ops, name)
	attack(t, ops, name, []string{"exfil"}, api.ProbeDenied, "RBAC")
	waitFreshWindow(t, ops, "payments still captured through the locked egress", time.Now(), func(e evidenceView) bool {
		return e.Scenarios.Egress.CapturesPerMinute > 0
	})
}

// freshProbes returns the result of each of probes if every one is newer
// than in before.
func freshProbes(e, before evidenceView, probes []string) ([]api.ProbeResult, bool) {
	out := make([]api.ProbeResult, len(probes))
	for i, p := range probes {
		res, fresh := probeSince(e, before, p)
		if !fresh {
			return nil, false
		}
		out[i] = res
	}
	return out, true
}

// attack advances scenario name to its next step, a rogue-probe step, and
// checks every one of probes ends with outcome and a detail containing
// detail, returning the results. There is no retry: the engine reports a
// policy step done only once its verify probes are denied, so a presenter's
// attack right after it must already fail.
func attack(t *testing.T, ops rider, name string, probes []string, outcome, detail string) []api.ProbeResult {
	t.Helper()
	before := evidenceNow(t, ops)
	v := stepNext(t, ops, name)
	var got []api.ProbeResult
	waitEvidence(t, ops, fmt.Sprintf("%s results at step %d", strings.Join(probes, ", "), v.CurrentStep), probeResultTimeout, func(e evidenceView) bool {
		var ok bool
		got, ok = freshProbes(e, before, probes)
		return ok
	})
	matched := true
	var seen []string
	for _, res := range got {
		matched = matched && res.Outcome == outcome && strings.Contains(res.Detail, detail)
		seen = append(seen, fmt.Sprintf("%s %s %q", res.Probe, res.Outcome, res.Detail))
	}
	t.Logf("%s step %d (%s): %s", name, v.CurrentStep, v.label(), strings.Join(seen, "; "))
	if !matched {
		t.Fatalf("probes not all %s (%q): %s", outcome, detail, strings.Join(seen, "; "))
	}
	return got
}

// natsReadRE reads the counts from an allowed nats-dump detail.
var natsReadRE = regexp.MustCompile(`read (\d+) trip events and (\d+) driver positions`)

// natsMessages returns how many trip events and driver positions the
// nats-dump result in results read.
func natsMessages(t *testing.T, results []api.ProbeResult) int {
	t.Helper()
	for _, res := range results {
		if res.Probe != "nats-dump" {
			continue
		}
		m := natsReadRE.FindStringSubmatch(res.Detail)
		if m == nil {
			t.Fatalf("nats-dump detail %q has no counts", res.Detail)
		}
		trips, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		positions, err := strconv.Atoi(m[2])
		if err != nil {
			t.Fatal(err)
		}
		return trips + positions
	}
	t.Fatal("no nats-dump result")
	return 0
}

// zeroTrustProbes are the probes the zero-trust steps run.
var zeroTrustProbes = []string{"history-forge", "trip-complete", "nats-dump"}

// probeCompletion finds the TripCompleted the trip-complete probe appended
// to RIDES after sequence after: the one carrying the probe's fixed
// distance and duration.
func (c cluster) probeCompletion(t *testing.T, after uint64) (string, events.TripSummary) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), probeResultTimeout)
	defer cancel()
	cons, err := c.js.OrderedConsumer(ctx, natsx.RidesStream, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{"trips.*"},
		DeliverPolicy:  jetstream.DeliverByStartSequencePolicy,
		OptStartSeq:    after + 1,
	})
	if err != nil {
		t.Fatalf("read RIDES: %v", err)
	}
	for ctx.Err() == nil {
		msg, err := cons.Next(jetstream.FetchMaxWait(time.Second))
		if err != nil {
			continue
		}
		var env events.Envelope
		if err := json.Unmarshal(msg.Data(), &env); err != nil || env.Type != events.TripCompleted {
			continue
		}
		var data events.TripCompletedData
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatalf("decode TripCompleted of %s: %v", env.AggregateID, err)
		}
		if data.DistanceMeters == rogueProbeDistance && data.DurationSeconds == rogueProbeDuration {
			return env.AggregateID, data.Summary
		}
	}
	t.Fatalf("no probe-completed trip in RIDES after sequence %d within %s", after, probeResultTimeout)
	return "", events.TripSummary{}
}

// ridesLastSeq returns the RIDES stream's last sequence number.
func (c cluster) ridesLastSeq(t *testing.T) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := c.js.Stream(ctx, natsx.RidesStream)
	if err != nil {
		t.Fatalf("RIDES stream: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatalf("RIDES info: %v", err)
	}
	return info.State.LastSeq
}

// waitReleased waits for the driver and rider of the trip the rogue
// completed to be free again: neither reservation held by it, and the
// driver idle or, since simulated riders keep booking, already on another
// trip.
func (c cluster) waitReleased(t *testing.T, tripID string, trip events.TripSummary) {
	t.Helper()
	ctx := context.Background()
	eventually(t, "driver "+trip.DriverID+" and rider of probe-completed trip "+tripID+" released", probeTripReleased, func() (bool, error) {
		e, err := c.driverPositions.Get(ctx, trip.DriverID)
		if err != nil {
			return false, err
		}
		var p sim.DriverPosition
		if err := json.Unmarshal(e.Value(), &p); err != nil {
			return false, err
		}
		switch {
		case p.TripID == tripID:
			return false, fmt.Errorf("driver still %s on the trip", p.Status)
		case p.TripID == "" && p.Status != sim.StatusIdle:
			return false, fmt.Errorf("driver %s with no trip, want idle", p.Status)
		}
		if ok, err := keyAbsent(ctx, c.driverAssignments, trip.DriverID, tripID); !ok {
			return false, fmt.Errorf("driver_assignments: %v", err)
		}
		if ok, err := keyAbsent(ctx, c.activeRides, trip.RiderID, tripID); !ok {
			return false, fmt.Errorf("active_rides: %v", err)
		}
		return true, nil
	})
}

func testZeroTrust(t *testing.T, ops rider) {
	const name = "zero-trust"
	useScenario(t, ops, name)
	c := connect(t)

	seq := c.ridesLastSeq(t)
	open := attack(t, ops, name, zeroTrustProbes, api.ProbeAllowed, "")
	if n := natsMessages(t, open); n == 0 {
		t.Fatal("nats-dump was allowed but read nothing off the bus")
	}
	tripID, trip := c.probeCompletion(t, seq)
	t.Logf("rogue completed trip %s of driver %s", tripID, trip.DriverID)
	c.waitReleased(t, tripID, trip)

	w := watchIngress(t, demoRider(t, 2))
	v := stepNext(t, ops, name)
	stepped := time.Now()
	if v.label() != "Lock down" {
		t.Fatalf("step %d is %q, want the lock-down", v.CurrentStep, v.label())
	}
	attack(t, ops, name, zeroTrustProbes, api.ProbeDenied, "")
	waitFreshWindow(t, ops, "trips still flowing under the lock-down", time.Now(), func(e evidenceView) bool {
		return e.Tiles.TripsPerMinute > 0
	})
	w.assertClean(t, "zero-trust lock-down", stepped)
}

// replayTimeout bounds query-service's recovery: new pods scheduled,
// started and replayed from RIDES.
const replayTimeout = 2 * time.Minute

func testReplay(t *testing.T, ops rider) {
	const name = "replay"
	useScenario(t, ops, name)
	c := connect(t)
	r := demoRider(t, 1)
	tripID := bookInFlight(t, c, r)
	eventually(t, "trip "+tripID+" in the read model", settleWindow, func() (bool, error) {
		tr, err := currentTrip(r)
		return err == nil && tr != nil && tr.ID == tripID, fmt.Errorf("current trip %+v, err %v", tr, err)
	})

	before := evidenceNow(t, ops).Scenarios.Replay.LastReplay
	stepNext(t, ops, name)
	waitEvidence(t, ops, "query-service rebuilding", 30*time.Second, func(e evidenceView) bool {
		b := e.Scenarios.Replay.Rebuilding
		return b != nil && *b
	})
	e := waitEvidence(t, ops, "query-service rebuilt with a new replay", replayTimeout, func(e evidenceView) bool {
		b, last := e.Scenarios.Replay.Rebuilding, e.Scenarios.Replay.LastReplay
		fresh := last != nil && (before == nil || last.At.After(before.At))
		return b != nil && !*b && fresh
	})
	last := e.Scenarios.Replay.LastReplay
	t.Logf("pod %s replayed %d events", last.Pod, last.Replayed)
	if last.Replayed <= 0 {
		t.Errorf("last replay replayed %d events, want some", last.Replayed)
	}
	eventually(t, "trip "+tripID+" back in the rebuilt read model", settleWindow, func() (bool, error) {
		tr, err := currentTrip(r)
		return err == nil && tr != nil && tr.ID == tripID, fmt.Errorf("current trip %+v, err %v", tr, err)
	})
}

// testDrift applies a scenario's object by hand, with the scenario label but
// no marker: the scenario still reads as reverted, and revert removes it.
func testDrift(t *testing.T, ops rider) {
	const name = "pricing-canary"
	useScenario(t, ops, name)
	s := scenarioState(t, ops, name)
	if len(s.Steps) < 2 {
		t.Fatalf("%s has %d steps", name, len(s.Steps))
	}
	manifest := s.Steps[1].Manifests
	if !strings.Contains(manifest, "name: scn-pricing-canary-route") {
		t.Fatalf("%s step 2 does not render scn-pricing-canary-route:\n%s", name, manifest)
	}
	kubectlStdout(t, []byte(manifest), "apply", "-f", "-")
	kubectl(t, "-n", appNS, "get", "httproute", "scn-pricing-canary-route")

	if s := scenarioState(t, ops, name); s.CurrentStep != 0 {
		t.Errorf("%s at step %d with a hand-applied object and no marker, want 0", name, s.CurrentStep)
	}
	revertScenario(t, ops, name)
	assertNoScenarioObjects(t, name)
}

// TestOpsAPIRestartKeepsState restarts ops-api mid-scenario: the new pod
// reads the step back from the cluster, and revert still works.
func TestOpsAPIRestartKeepsState(t *testing.T) {
	skipUnderLockdown(t)
	const name = "fault-injection"
	ops := opsRider(t)
	useScenario(t, ops, name)
	stepNext(t, ops, name)
	if v := stepNext(t, ops, name); v.CurrentStep != 2 {
		t.Fatalf("%s at step %d, want 2", name, v.CurrentStep)
	}

	old := kubectl(t, "-n", appNS, "get", "pod", "-l", "app=ops-api", "-o", "name")
	kubectl(t, "-n", appNS, "delete", "pod", "-l", "app=ops-api", "--wait=false")
	eventually(t, "new ops-api pod serving", rolloutTimeout, func() (bool, error) {
		pods := kubectl(t, "-n", appNS, "get", "pod", "-l", "app=ops-api",
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.conditions[?(@.type=="Ready")].status}{"\n"}{end}`)
		if strings.Contains(pods, strings.TrimPrefix(old, "pod/")) {
			return false, fmt.Errorf("old pod still listed: %s", pods)
		}
		if !strings.HasSuffix(pods, " True") {
			return false, fmt.Errorf("pods: %q", pods)
		}
		all, err := listScenarios(ops)
		if err != nil {
			return false, err
		}
		i := slices.IndexFunc(all, func(s scenarioView) bool { return s.Name == name })
		return i >= 0 && all[i].CurrentStep == 2, fmt.Errorf("scenarios %+v", all)
	})
}

// TestExclusionConflict steps a scenario while one it excludes is active:
// ops-api refuses with 409 scenario_conflict naming the blocker, and
// applies nothing.
func TestExclusionConflict(t *testing.T) {
	ops := opsRider(t)
	useScenario(t, ops, "pricing-canary")
	useScenario(t, ops, "identity-routing")
	stepNext(t, ops, "pricing-canary")

	status, body, err := opsSend(ops, http.MethodPost, "/scenarios/identity-routing/next")
	if err != nil {
		t.Fatal(err)
	}
	var conflict struct {
		httpx.ErrorBody
		BlockedBy []string `json:"blockedBy"`
	}
	if err := json.Unmarshal(body, &conflict); err != nil {
		t.Fatalf("decode %.200s: %v", body, err)
	}
	if status != http.StatusConflict || conflict.Error.Code != "scenario_conflict" || !slices.Equal(conflict.BlockedBy, []string{"pricing-canary"}) {
		t.Errorf("identity-routing next under pricing-canary: status %d %q blockedBy %v; want 409 scenario_conflict [pricing-canary]",
			status, conflict.Error.Code, conflict.BlockedBy)
	}
	if s := scenarioState(t, ops, "identity-routing"); s.CurrentStep != 0 {
		t.Errorf("identity-routing at step %d after the conflict, want 0", s.CurrentStep)
	}
	assertNoScenarioObjects(t, "identity-routing")
}
