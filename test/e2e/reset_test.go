//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
)

const (
	// resetBound is the longest one reset may take.
	resetBound = 30 * time.Second
	// tripsFlowBound is how soon after a reset trips must flow again.
	tripsFlowBound = 120 * time.Second
	resets         = 10
)

// allScenarios lists every scenario ops-api serves.
var allScenarios = []string{
	"pricing-canary", "identity-routing", "dispatch-mirror", "fault-injection",
	"resilience", "egress-control", "zero-trust", "replay",
}

// resetResult is the POST /reset body.
type resetResult struct {
	DurationMs int64 `json:"durationMs"`
	Steps      []struct {
		Name       string `json:"name"`
		DurationMs int64  `json:"durationMs"`
	} `json:"steps"`
}

// endSessionResult is the POST /end-session body.
type endSessionResult struct {
	GuestsDeleted int         `json:"guestsDeleted"`
	Reset         resetResult `json:"reset"`
}

// resetDemo resets the demo through ops-api and fails the test if the
// reset took longer than resetBound, as the caller saw it.
func resetDemo(t *testing.T, ops rider) resetResult {
	t.Helper()
	start := time.Now()
	var res resetResult
	opsJSON(t, ops, http.MethodPost, "/reset", &res)
	if took := time.Since(start); took > resetBound {
		t.Errorf("reset took %s, want under %s (ops-api measured %d ms)", took.Round(time.Millisecond), resetBound, res.DurationMs)
	}
	return res
}

// endSession ends the guest session through ops-api: it rotates the join
// code, deletes every guest and its history, then resets the demo.
func endSession(t *testing.T, ops rider) endSessionResult {
	t.Helper()
	var res endSessionResult
	opsJSON(t, ops, http.MethodPost, "/end-session", &res)
	t.Logf("session ended: %d guests deleted, reset in %d ms", res.GuestsDeleted, res.Reset.DurationMs)
	return res
}

// waitTripsFlowing waits for ops-api to count trip events again.
func waitTripsFlowing(t *testing.T, ops rider) {
	t.Helper()
	waitEvidence(t, ops, "trips flowing", tripsFlowBound, func(e evidenceView) bool { return e.Tiles.TripsPerMinute > 0 })
}

// assertAllReverted fails the test unless every scenario is at step 0 with
// no labeled object left.
func assertAllReverted(t *testing.T, ops rider) {
	t.Helper()
	all, err := listScenarios(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.CurrentStep != 0 {
			t.Errorf("%s at step %d, want 0", s.Name, s.CurrentStep)
		}
	}
	for _, name := range allScenarios {
		assertNoScenarioObjects(t, name)
	}
}

// staleAssignments lists driver_assignments entries held by a trip that
// has ended or that RIDES does not know, as driver=trip (state).
func (c cluster) staleAssignments(ctx context.Context) ([]string, error) {
	keys, err := c.driverAssignments.Keys(ctx)
	if errors.Is(err, jetstream.ErrNoKeysFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rides, err := c.js.Stream(ctx, natsx.RidesStream)
	if err != nil {
		return nil, err
	}
	var stale []string
	for _, driver := range keys {
		e, err := c.driverAssignments.Get(ctx, driver)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		tripID := string(e.Value())
		msg, err := rides.GetLastMsgForSubject(ctx, natsx.TripSubject(tripID))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			stale = append(stale, fmt.Sprintf("%s=%s (no events)", driver, tripID))
			continue
		}
		if err != nil {
			return nil, err
		}
		var env events.Envelope
		if err := json.Unmarshal(msg.Data, &env); err != nil {
			return nil, fmt.Errorf("decode last event of %s: %w", tripID, err)
		}
		switch env.Type {
		case events.TripCompleted, events.RideCancelled, events.NoDriverFound:
			stale = append(stale, fmt.Sprintf("%s=%s (%s)", driver, tripID, env.Type))
		}
	}
	return stale, nil
}

// TestResetTenTimes resets the demo ten times in a row, each under 30 s,
// then checks the demo came back: trips flow, every driver reservation
// belongs to a live trip, the seeded history is intact and guest rides
// are gone while the guest itself stays.
func TestResetTenTimes(t *testing.T) {
	skipUnderLockdown(t)
	ops := opsRider(t)
	c := connect(t)
	g := joinGuest(t, ops)
	guestTrip := bookAndCancel(t, c, g.rider)

	for i := 1; i <= resets; i++ {
		res := resetDemo(t, ops)
		t.Logf("reset %d: %d ms", i, res.DurationMs)
	}
	assertAllReverted(t, ops)
	waitTripsFlowing(t, ops)
	eventually(t, "driver_assignments held only by live trips", settleWindow, func() (bool, error) {
		stale, err := c.staleAssignments(context.Background())
		if err != nil {
			return false, err
		}
		return len(stale) == 0, fmt.Errorf("stale: %s", strings.Join(stale, ", "))
	})

	demo := demoRider(t, 1)
	seeded := 0
	for _, h := range allHistory(t, demo) {
		if strings.HasPrefix(h.TripID, "seed-"+demo.username+"-") {
			seeded++
		}
	}
	if seeded < seedsPerRider {
		t.Errorf("%s has %d seeded rides after the resets, want at least %d", demo.username, seeded, seedsPerRider)
	}

	// Reset keeps guests, so the guest can still sign in and read its history.
	g = refreshedGuest(t, g)
	if page, err := historyPage(g.rider, "", maxHistoryLimit); err != nil || len(page.Rides) != 0 {
		t.Errorf("guest history after the resets: %d rides, err %v; want none (ride %s gone)", len(page.Rides), err, guestTrip)
	}
}

// TestResetMidScenario resets with scenarios part way through and checks
// every scenario is reverted, nothing labeled is left and trips flow.
func TestResetMidScenario(t *testing.T) {
	skipUnderLockdown(t)
	ops := opsRider(t)
	for _, name := range []string{"pricing-canary", "resilience", "zero-trust"} {
		useScenario(t, ops, name)
	}
	stepNext(t, ops, "pricing-canary")
	stepNext(t, ops, "pricing-canary")
	stepNext(t, ops, "resilience")
	stepNext(t, ops, "zero-trust")
	stepNext(t, ops, "zero-trust")

	res := resetDemo(t, ops)
	t.Logf("reset mid-scenario in %d ms", res.DurationMs)
	assertAllReverted(t, ops)
	waitTripsFlowing(t, ops)
}

// TestEndSession ends the guest session with a guest who has ridden: the
// old code stops working, the guest can no longer refresh and its history
// is gone, while a demo rider's history, including a ride booked with a
// forged guest header, is untouched and no guest is left.
func TestEndSession(t *testing.T) {
	skipUnderLockdown(t)
	ops := opsRider(t)
	c := connect(t)
	requireNoGuests(t, ops)

	demo := demoRider(t, 2)
	spoofed := bookAndCancel(t, c, demo, withHeader(httpx.RiderGuestHeader, "true"))
	before := allHistory(t, demo)

	oldCode := joinCode(t, ops).Code
	g := joinGuest(t, ops)
	guestTrip := bookAndCancel(t, c, g.rider)

	res := endSession(t, ops)
	if res.GuestsDeleted != 1 {
		t.Errorf("ending the session deleted %d guests, want 1", res.GuestsDeleted)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if o := joinUntilFinal(ctx, httpClient, oldCode); o.tokens != nil || o.code != "invalid_code" {
		if o.tokens != nil {
			deleteGuests(t, []guest{newGuest(*o.tokens)})
		}
		t.Errorf("join with the old code: code %q, err %v; want 403 invalid_code", o.code, o.err)
	}
	status, _, code, err := refreshGuest(g)
	if err != nil || status != http.StatusUnauthorized || code != "session_ended" {
		t.Errorf("guest refresh after session end: status %d %q, err %v; want 401 session_ended", status, code, err)
	}
	if page, err := historyPage(g.rider, "", maxHistoryLimit); err != nil || len(page.Rides) != 0 {
		t.Errorf("guest history after session end: %d rides, err %v; want none (ride %s gone)", len(page.Rides), err, guestTrip)
	}

	after := allHistory(t, demo)
	if !slices.Equal(tripIDs(before), tripIDs(after)) {
		t.Errorf("%s's history changed across the session end: %d rides before, %d after", demo.username, len(before), len(after))
	}
	if status, _, code, err := historyRide(demo, spoofed); err != nil || status != http.StatusOK {
		t.Errorf("ride %s booked with a forged guest header: status %d %s, err %v; want it kept", spoofed, status, code, err)
	}
	if jc := joinCode(t, ops); jc.Guests != 0 {
		t.Errorf("join code reports %d guests after ending the session, want 0", jc.Guests)
	}
}
