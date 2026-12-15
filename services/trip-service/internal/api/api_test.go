//go:build integration

package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	contract "github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/trip-service/internal/api"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
	"github.com/day0ops/hail/services/trip-service/internal/quote"
	"github.com/day0ops/hail/services/trip-service/internal/trip"
)

// sfPickup and sfDropoff are two points inside geo.ServiceArea, matching the
// fixtures used by the other services' tests.
var (
	sfPickup  = events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Pickup"}
	sfDropoff = events.Place{Lat: 37.7849, Lng: -122.4094, Label: "Dropoff"}
)

// fakePricing stands in for the pricing service: a fixed fare and version,
// used so these tests exercise trip-service's own logic rather than the
// real fare formula.
func fakePricing(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-pricing-version", "v1")
		httpx.WriteJSON(w, http.StatusOK, contract.PriceResponse{FareCents: 1234, Currency: "USD", Version: "v1"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithSharedNATS(m))
}

// testEnv is an api.Server wired against the package's shared NATS container
// and a fake pricing service, plus the JetStream context the tests need for
// direct assertions (stream contents, seeding KV state). Every test uses its
// own trip, rider and driver ids.
type testEnv struct {
	srv *api.Server
	js  jetstream.JetStream
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	url := testutil.SharedNATS(t)
	nc, js, err := natsx.Connect(url, "trip-service-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)

	ctx := context.Background()
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}

	activeRidesKV, err := js.KeyValue(ctx, natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	driverAssignmentsKV, err := js.KeyValue(ctx, natsx.DriverAssignmentsBucket)
	if err != nil {
		t.Fatalf("driver_assignments kv: %v", err)
	}
	positionsKV, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatalf("driver_positions kv: %v", err)
	}

	signer, err := quote.NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatalf("signer: %v", err)
	}

	pricingSrv := fakePricing(t)

	srv := &api.Server{
		Store:             &natsx.Store{JS: js},
		ActiveRides:       &kv.Reservations{KV: activeRidesKV},
		DriverAssignments: &kv.Reservations{KV: driverAssignmentsKV},
		Positions:         positionsKV,
		Fleet:             api.NewFleet(),
		Signer:            signer,
		Pricing:           &pricing.Client{BaseURL: pricingSrv.URL, HTTPClient: httpx.Client()},
		Now:               time.Now,
		JS:                js,
	}
	return &testEnv{srv: srv, js: js}
}

func (e *testEnv) handler() http.Handler { return e.srv.Handler() }

// do sends a request to h and returns the recorded response. riderID is set
// as x-rider-id when non-empty.
func do(t *testing.T, h http.Handler, method, path, body, riderID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if riderID != "" {
		req.Header.Set("x-rider-id", riderID)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func placeJSON(t *testing.T, p events.Place) string {
	t.Helper()
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal place: %v", err)
	}
	return string(data)
}

// getQuote requests a quote for riderID and returns its token.
func getQuote(t *testing.T, h http.Handler, riderID string) contract.QuoteResponse {
	t.Helper()
	body := fmt.Sprintf(`{"pickup":%s,"dropoff":%s}`, placeJSON(t, sfPickup), placeJSON(t, sfDropoff))
	rec := do(t, h, http.MethodPost, "/quotes", body, riderID)
	if rec.Code != http.StatusOK {
		t.Fatalf("quote status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var q contract.QuoteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil {
		t.Fatalf("decode quote: %v", err)
	}
	return q
}

// bookTrip books tripID for riderID with a fresh quote, failing the test if
// it doesn't return 200.
func bookTrip(t *testing.T, h http.Handler, riderID, tripID string) trip.Trip {
	t.Helper()
	return bookWithGuest(t, h, riderID, tripID, "")
}

// seedDriver writes a driver_positions entry so assign has a profile to copy.
func (e *testEnv) seedDriver(t *testing.T, driverID string) {
	t.Helper()
	positions, err := e.js.KeyValue(context.Background(), natsx.DriverPositionsBucket)
	if err != nil {
		t.Fatalf("driver_positions kv: %v", err)
	}
	pos := sim.DriverPosition{
		Lat: 37.77, Lng: -122.42, Status: sim.StatusIdle,
		Profile:   events.DriverProfile{Name: "Driver " + driverID, Rating: 4.9, Car: "Toyota Camry", Color: "Black", Plate: "ABC123"},
		UpdatedAt: time.Now(),
	}
	data, err := json.Marshal(pos)
	if err != nil {
		t.Fatalf("marshal driver position: %v", err)
	}
	if _, err := positions.Put(context.Background(), driverID, data); err != nil {
		t.Fatalf("put driver position: %v", err)
	}
}

func assignDriver(t *testing.T, h http.Handler, tripID, driverID string) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"driverId":%q,"etaSeconds":120}`, driverID)
	return do(t, h, http.MethodPost, "/rides/"+tripID+"/assign", body, "")
}

// loadEvents replays subject directly off the store, for assertions tests
// make about exactly what was appended.
func (e *testEnv) loadEvents(t *testing.T, tripID string) []events.Envelope {
	t.Helper()
	evs, _, err := (&natsx.Store{JS: e.js}).Load(context.Background(), natsx.TripSubject(tripID))
	if err != nil {
		t.Fatalf("load %s: %v", tripID, err)
	}
	return evs
}

// ridesMsgCount returns the RIDES stream's total message count across every
// subject, for asserting that a rejected command appended nothing anywhere
// on trips.>, not just on the subject it named.
func (e *testEnv) ridesMsgCount(t *testing.T) uint64 {
	t.Helper()
	stream, err := e.js.Stream(context.Background(), natsx.RidesStream)
	if err != nil {
		t.Fatalf("stream %s: %v", natsx.RidesStream, err)
	}
	info, err := stream.Info(context.Background())
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	return info.State.Msgs
}

// buildCompletedTrip appends a full RideRequested..TripCompleted stream for
// tripID directly through the store (bypassing HTTP), for tests that need a
// terminal trip to seed stale KV state against.
func (e *testEnv) buildCompletedTrip(t *testing.T, tripID, riderID, driverID string) {
	t.Helper()
	store := &natsx.Store{JS: e.js}
	ctx := context.Background()
	subject := natsx.TripSubject(tripID)
	now := time.Now()

	req := trip.Request(tripID, events.RideRequestedData{
		RiderID: riderID, RiderTier: "standard", Pickup: sfPickup, Dropoff: sfDropoff,
		FareCents: 1234, Currency: "USD", PricingVersion: "v1",
	}, now)
	seq, err := store.Append(ctx, subject, 0, req)
	if err != nil {
		t.Fatalf("append RideRequested: %v", err)
	}
	tp, err := trip.Fold([]events.Envelope{req})
	if err != nil {
		t.Fatalf("fold: %v", err)
	}

	steps := []func(trip.Trip) (events.Envelope, error){
		func(cur trip.Trip) (events.Envelope, error) {
			return cur.Assign(driverID, events.DriverProfile{Name: "D"}, 60, now)
		},
		func(cur trip.Trip) (events.Envelope, error) { return cur.Arrive(now) },
		func(cur trip.Trip) (events.Envelope, error) { return cur.Start(now) },
		func(cur trip.Trip) (events.Envelope, error) { return cur.Complete(1000, 300, now) },
	}
	evs := []events.Envelope{req}
	for _, step := range steps {
		e, err := step(tp)
		if err != nil {
			t.Fatalf("decide: %v", err)
		}
		seq, err = store.Append(ctx, subject, seq, e)
		if err != nil {
			t.Fatalf("append %s: %v", e.Type, err)
		}
		evs = append(evs, e)
		tp, err = trip.Fold(evs)
		if err != nil {
			t.Fatalf("fold: %v", err)
		}
	}
	if tp.State != trip.Completed {
		t.Fatalf("want Completed, got %s", tp.State)
	}
}

// TestBookIdempotentDoubleSubmit covers a double-submitted booking: two concurrent POST /rides with the same tripId both succeed,
// carry the same trip in their response, the stream holds exactly one
// RideRequested, and active_rides ends up holding that tripId.
func TestBookIdempotentDoubleSubmit(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	q := getQuote(t, h, "rider-1")
	body := fmt.Sprintf(`{"tripId":"trip-double","quoteToken":%q}`, q.QuoteToken)

	const n = 2
	var wg sync.WaitGroup
	codes := make([]int, n)
	bodies := make([]trip.Trip, n)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := do(t, h, http.MethodPost, "/rides", body, "rider-1")
			codes[i] = rec.Code
			if rec.Code == http.StatusOK {
				if err := json.Unmarshal(rec.Body.Bytes(), &bodies[i]); err != nil {
					t.Errorf("decode response %d: %v", i, err)
				}
			}
		}(i)
	}
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("call %d status = %d, want 200", i, code)
		}
	}
	if !reflect.DeepEqual(bodies[0], bodies[1]) {
		t.Fatalf("responses differ: %+v vs %+v", bodies[0], bodies[1])
	}

	evs := env.loadEvents(t, "trip-double")
	if len(evs) != 1 {
		t.Fatalf("want 1 event, got %d", len(evs))
	}
	if evs[0].Type != events.RideRequested {
		t.Fatalf("want RideRequested, got %s", evs[0].Type)
	}

	activeRides, err := env.js.KeyValue(context.Background(), natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	entry, err := activeRides.Get(context.Background(), "rider-1")
	if err != nil {
		t.Fatalf("get active_rides: %v", err)
	}
	if string(entry.Value()) != "trip-double" {
		t.Fatalf("active_rides holder = %s, want trip-double", entry.Value())
	}
}

// TestBookTripConflictReleases checks the rare tripId-collision path: when
// two different riders race to book the same tripId, the loser gets 409
// trip_conflict and its own active_rides reservation is released, so it can
// book immediately afterward.
func TestBookTripConflictReleases(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	qa := getQuote(t, h, "rider-conflict-a")
	qb := getQuote(t, h, "rider-conflict-b")
	bodyA := fmt.Sprintf(`{"tripId":"trip-collide","quoteToken":%q}`, qa.QuoteToken)
	bodyB := fmt.Sprintf(`{"tripId":"trip-collide","quoteToken":%q}`, qb.QuoteToken)

	var wg sync.WaitGroup
	var recA, recB *httptest.ResponseRecorder
	wg.Add(2)
	go func() {
		defer wg.Done()
		recA = do(t, h, http.MethodPost, "/rides", bodyA, "rider-conflict-a")
	}()
	go func() {
		defer wg.Done()
		recB = do(t, h, http.MethodPost, "/rides", bodyB, "rider-conflict-b")
	}()
	wg.Wait()

	var loserRider string
	var loserRec *httptest.ResponseRecorder
	switch {
	case recA.Code == http.StatusOK && recB.Code == http.StatusConflict:
		loserRider, loserRec = "rider-conflict-b", recB
	case recB.Code == http.StatusOK && recA.Code == http.StatusConflict:
		loserRider, loserRec = "rider-conflict-a", recA
	default:
		t.Fatalf("want one 200 and one 409, got %d (%s) and %d (%s)",
			recA.Code, recA.Body.String(), recB.Code, recB.Body.String())
	}
	if !strings.Contains(loserRec.Body.String(), "trip_conflict") {
		t.Fatalf("loser body = %s, want trip_conflict code", loserRec.Body.String())
	}

	activeRides, err := env.js.KeyValue(context.Background(), natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Get(context.Background(), loserRider); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want active_rides/%s released, got err = %v", loserRider, err)
	}

	bookTrip(t, h, loserRider, "trip-after-collision")
}

// TestBookSecondRideConflicts checks that a rider with an active ride gets
// 409 ride_active when booking a different tripId.
func TestBookSecondRideConflicts(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	bookTrip(t, h, "rider-2", "trip-first")

	q := getQuote(t, h, "rider-2")
	body := fmt.Sprintf(`{"tripId":"trip-second","quoteToken":%q}`, q.QuoteToken)
	rec := do(t, h, http.MethodPost, "/rides", body, "rider-2")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "ride_active") {
		t.Errorf("body = %s, want ride_active code", rec.Body.String())
	}
}

// TestBadQuoteNoEvent covers bad quote tokens: a
// tampered, expired or other-rider token is rejected without appending any
// event.
func TestBadQuoteNoEvent(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	t.Run("tampered", func(t *testing.T) {
		before := env.ridesMsgCount(t)
		q := getQuote(t, h, "rider-tampered")
		tampered := q.QuoteToken[:len(q.QuoteToken)-1]
		if strings.HasSuffix(q.QuoteToken, "A") {
			tampered += "B"
		} else {
			tampered += "A"
		}
		body := fmt.Sprintf(`{"tripId":"trip-tampered","quoteToken":%q}`, tampered)
		rec := do(t, h, http.MethodPost, "/rides", body, "rider-tampered")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_quote") {
			t.Fatalf("status = %d, body = %s, want 400 invalid_quote", rec.Code, rec.Body.String())
		}
		if got, want := env.ridesMsgCount(t), before; got != want {
			t.Fatalf("RIDES stream message count = %d, want unchanged %d", got, want)
		}
	})

	t.Run("expired", func(t *testing.T) {
		before := env.ridesMsgCount(t)
		past, err := env.srv.Signer.Sign(quote.Claims{
			RiderID: "rider-expired", RiderTier: "standard",
			Pickup: sfPickup, Dropoff: sfDropoff,
			FareCents: 1234, Currency: "USD", PricingVersion: "v1",
			ExpiresAt: time.Now().Add(-time.Minute),
		})
		if err != nil {
			t.Fatalf("sign expired: %v", err)
		}
		body := fmt.Sprintf(`{"tripId":"trip-expired","quoteToken":%q}`, past)
		rec := do(t, h, http.MethodPost, "/rides", body, "rider-expired")
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "expired_quote") {
			t.Fatalf("status = %d, body = %s, want 400 expired_quote", rec.Code, rec.Body.String())
		}
		if got, want := env.ridesMsgCount(t), before; got != want {
			t.Fatalf("RIDES stream message count = %d, want unchanged %d", got, want)
		}
	})

	t.Run("other rider", func(t *testing.T) {
		before := env.ridesMsgCount(t)
		q := getQuote(t, h, "rider-owner")
		body := fmt.Sprintf(`{"tripId":"trip-mismatch","quoteToken":%q}`, q.QuoteToken)
		rec := do(t, h, http.MethodPost, "/rides", body, "rider-other")
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "quote_rider_mismatch") {
			t.Fatalf("status = %d, body = %s, want 403 quote_rider_mismatch", rec.Code, rec.Body.String())
		}
		if got, want := env.ridesMsgCount(t), before; got != want {
			t.Fatalf("RIDES stream message count = %d, want unchanged %d", got, want)
		}
	})
}

// TestAssignDriverBusy checks that assigning the same driver to a second
// trip while the first assignment stands gets 409 driver_busy.
func TestAssignDriverBusy(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-busy")

	bookTrip(t, h, "rider-a", "trip-a")
	bookTrip(t, h, "rider-b", "trip-b")

	rec := assignDriver(t, h, "trip-a", "driver-busy")
	if rec.Code != http.StatusOK {
		t.Fatalf("first assign status = %d, body = %s", rec.Code, rec.Body.String())
	}

	rec = assignDriver(t, h, "trip-b", "driver-busy")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "driver_busy") {
		t.Fatalf("second assign status = %d, body = %s, want 409 driver_busy", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "trip-b") {
		t.Errorf("body = %s, want the trip-b trip in the 409 body", rec.Body.String())
	}
}

// TestAssignTwoDriversRace is the assign-side analogue of the booking race:
// two different drivers assigned to the same trip concurrently must yield
// exactly one winner, exactly one DriverAssigned event, and the loser's
// driver reservation released.
func TestAssignTwoDriversRace(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-race-a")
	env.seedDriver(t, "driver-race-b")

	bookTrip(t, h, "rider-assign-race", "trip-assign-race")

	var wg sync.WaitGroup
	var recA, recB *httptest.ResponseRecorder
	wg.Add(2)
	go func() {
		defer wg.Done()
		recA = assignDriver(t, h, "trip-assign-race", "driver-race-a")
	}()
	go func() {
		defer wg.Done()
		recB = assignDriver(t, h, "trip-assign-race", "driver-race-b")
	}()
	wg.Wait()

	var winnerDriver, loserDriver string
	switch {
	case recA.Code == http.StatusOK && recB.Code == http.StatusConflict:
		winnerDriver, loserDriver = "driver-race-a", "driver-race-b"
	case recB.Code == http.StatusOK && recA.Code == http.StatusConflict:
		winnerDriver, loserDriver = "driver-race-b", "driver-race-a"
	default:
		t.Fatalf("want one 200 and one 409, got %d (%s) and %d (%s)",
			recA.Code, recA.Body.String(), recB.Code, recB.Body.String())
	}

	count := 0
	for _, e := range env.loadEvents(t, "trip-assign-race") {
		if e.Type == events.DriverAssigned {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("want 1 DriverAssigned event, got %d", count)
	}

	driverAssignments, err := env.js.KeyValue(context.Background(), natsx.DriverAssignmentsBucket)
	if err != nil {
		t.Fatalf("driver_assignments kv: %v", err)
	}
	entry, err := driverAssignments.Get(context.Background(), winnerDriver)
	if err != nil {
		t.Fatalf("get driver_assignments/%s: %v", winnerDriver, err)
	}
	if string(entry.Value()) != "trip-assign-race" {
		t.Fatalf("driver_assignments/%s holder = %s, want trip-assign-race", winnerDriver, entry.Value())
	}
	if _, err := driverAssignments.Get(context.Background(), loserDriver); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want driver_assignments/%s released, got err = %v", loserDriver, err)
	}
}

// TestCancelBeforeAssignment checks cancelling a trip that's still Requested
// (no driver ever assigned): it succeeds, releases active_rides (there's no
// driver_assignments to release), and the rider can book again.
func TestCancelBeforeAssignment(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	bookTrip(t, h, "rider-cancel-early", "trip-cancel-early")

	rec := do(t, h, http.MethodPost, "/rides/trip-cancel-early/cancel", `{}`, "rider-cancel-early")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var cancelled trip.Trip
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatalf("decode cancelled trip: %v", err)
	}
	if cancelled.State != trip.Cancelled {
		t.Fatalf("state = %s, want Cancelled", cancelled.State)
	}

	activeRides, err := env.js.KeyValue(context.Background(), natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Get(context.Background(), "rider-cancel-early"); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want active_rides released, got err = %v", err)
	}

	bookTrip(t, h, "rider-cancel-early", "trip-cancel-early-again")
}

// TestCancelByNonOwner checks that a rider other than the trip's owner gets
// 404 trip_not_found (not 403): a non-owner learns nothing about whether the
// trip exists or what state it's in.
func TestCancelByNonOwner(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	bookTrip(t, h, "rider-owner-cancel", "trip-owner-cancel")

	rec := do(t, h, http.MethodPost, "/rides/trip-owner-cancel/cancel", `{}`, "rider-not-owner")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "trip_not_found") {
		t.Errorf("body = %s, want trip_not_found code", rec.Body.String())
	}

	// The trip was never actually cancelled.
	evs := env.loadEvents(t, "trip-owner-cancel")
	for _, e := range evs {
		if e.Type == events.RideCancelled {
			t.Fatalf("trip was cancelled by a non-owner")
		}
	}
}

// TestTakeoverRaceConcurrentBookings covers the takeover race: active_rides
// is seeded with a stale
// reservation pointing at a Completed trip, then several concurrent
// bookings of the same new tripId race to take it over. Every one of them
// must return 200 (never 500), with exactly one RideRequested appended and
// active_rides left holding the new tripId.
func TestTakeoverRaceConcurrentBookings(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	env.buildCompletedTrip(t, "trip-old-race", "rider-takeover-race", "driver-takeover-race-old")

	activeRides, err := env.js.KeyValue(context.Background(), natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Put(context.Background(), "rider-takeover-race", []byte("trip-old-race")); err != nil {
		t.Fatalf("seed stale reservation: %v", err)
	}

	q := getQuote(t, h, "rider-takeover-race")
	body := fmt.Sprintf(`{"tripId":"trip-new-race","quoteToken":%q}`, q.QuoteToken)

	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	recs := make([]*httptest.ResponseRecorder, n)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			recs[i] = do(t, h, http.MethodPost, "/rides", body, "rider-takeover-race")
			codes[i] = recs[i].Code
		}(i)
	}
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("call %d status = %d, want 200, body = %s", i, code, recs[i].Body.String())
		}
	}

	evs := env.loadEvents(t, "trip-new-race")
	if len(evs) != 1 {
		t.Fatalf("want 1 event, got %d", len(evs))
	}

	entry, err := activeRides.Get(context.Background(), "rider-takeover-race")
	if err != nil {
		t.Fatalf("get active_rides: %v", err)
	}
	if string(entry.Value()) != "trip-new-race" {
		t.Fatalf("active_rides holder = %s, want trip-new-race", entry.Value())
	}
}

// TestAssignTakeoverRaceConcurrent is TestTakeoverRaceConcurrentBookings's
// assign-side equivalent: driver_assignments is seeded with a stale
// reservation pointing at a Completed trip, then several concurrent assign
// calls for the same driver and new trip race to take it over. Every call
// must return 200, with exactly one DriverAssigned appended and
// driver_assignments left holding the new trip.
func TestAssignTakeoverRaceConcurrent(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-takeover-race")

	env.buildCompletedTrip(t, "trip-old-driver-race", "rider-old-driver-race", "driver-takeover-race")

	driverAssignments, err := env.js.KeyValue(context.Background(), natsx.DriverAssignmentsBucket)
	if err != nil {
		t.Fatalf("driver_assignments kv: %v", err)
	}
	if _, err := driverAssignments.Put(context.Background(), "driver-takeover-race", []byte("trip-old-driver-race")); err != nil {
		t.Fatalf("seed stale reservation: %v", err)
	}

	bookTrip(t, h, "rider-new-driver-race", "trip-new-driver-race")

	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	recs := make([]*httptest.ResponseRecorder, n)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			recs[i] = assignDriver(t, h, "trip-new-driver-race", "driver-takeover-race")
			codes[i] = recs[i].Code
		}(i)
	}
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("call %d status = %d, want 200, body = %s", i, code, recs[i].Body.String())
		}
	}

	count := 0
	for _, e := range env.loadEvents(t, "trip-new-driver-race") {
		if e.Type == events.DriverAssigned {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("want 1 DriverAssigned event, got %d", count)
	}

	entry, err := driverAssignments.Get(context.Background(), "driver-takeover-race")
	if err != nil {
		t.Fatalf("get driver_assignments: %v", err)
	}
	if string(entry.Value()) != "trip-new-driver-race" {
		t.Fatalf("driver_assignments holder = %s, want trip-new-driver-race", entry.Value())
	}
}

// TestCancelEnRouteReleases covers a rider cancelling while the driver is
// en route: cancelling after assignment releases both KV keys and the rider
// can book again immediately.
func TestCancelEnRouteReleases(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-cancel")

	bookTrip(t, h, "rider-cancel", "trip-cancel")
	if rec := assignDriver(t, h, "trip-cancel", "driver-cancel"); rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, body = %s", rec.Code, rec.Body.String())
	}

	rec := do(t, h, http.MethodPost, "/rides/trip-cancel/cancel", `{}`, "rider-cancel")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", rec.Code, rec.Body.String())
	}

	ctx := context.Background()
	driverAssignments, err := env.js.KeyValue(ctx, natsx.DriverAssignmentsBucket)
	if err != nil {
		t.Fatalf("driver_assignments kv: %v", err)
	}
	if _, err := driverAssignments.Get(ctx, "driver-cancel"); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want driver_assignments released, got err = %v", err)
	}
	activeRides, err := env.js.KeyValue(ctx, natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Get(ctx, "rider-cancel"); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want active_rides released, got err = %v", err)
	}

	bookTrip(t, h, "rider-cancel", "trip-cancel-again")
}

// TestNoDriverReleases covers an exhausted fleet:
// no-driver is terminal, releases active_rides, and the rider can book again
// immediately.
func TestNoDriverReleases(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	bookTrip(t, h, "rider-nodriver", "trip-nodriver")

	rec := do(t, h, http.MethodPost, "/rides/trip-nodriver/no-driver", `{}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("no-driver status = %d, body = %s", rec.Code, rec.Body.String())
	}

	ctx := context.Background()
	activeRides, err := env.js.KeyValue(ctx, natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Get(ctx, "rider-nodriver"); !errors.Is(err, jetstream.ErrKeyNotFound) {
		t.Fatalf("want active_rides released, got err = %v", err)
	}

	bookTrip(t, h, "rider-nodriver", "trip-nodriver-again")
}

// TestTakeoverStaleReservation checks that a stale active_rides reservation
// left by a terminal trip is taken over rather than blocking a new booking.
func TestTakeoverStaleReservation(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	env.buildCompletedTrip(t, "trip-old", "rider-takeover", "driver-takeover-old")

	ctx := context.Background()
	activeRides, err := env.js.KeyValue(ctx, natsx.ActiveRidesBucket)
	if err != nil {
		t.Fatalf("active_rides kv: %v", err)
	}
	if _, err := activeRides.Put(ctx, "rider-takeover", []byte("trip-old")); err != nil {
		t.Fatalf("seed stale reservation: %v", err)
	}

	booked := bookTrip(t, h, "rider-takeover", "trip-new")
	if booked.ID != "trip-new" {
		t.Fatalf("want trip-new booked, got %s", booked.ID)
	}

	entry, err := activeRides.Get(ctx, "rider-takeover")
	if err != nil {
		t.Fatalf("get active_rides after takeover: %v", err)
	}
	if string(entry.Value()) != "trip-new" {
		t.Fatalf("want active_rides held by trip-new, got %s", entry.Value())
	}
}

// TestRepeatTransitionIs200 checks that repeating an already-applied
// transition (arrive after DriverArrived) returns 200 both times and
// appends only one event.
func TestRepeatTransitionIs200(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-repeat")

	bookTrip(t, h, "rider-repeat", "trip-repeat")
	if rec := assignDriver(t, h, "trip-repeat", "driver-repeat"); rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, body = %s", rec.Code, rec.Body.String())
	}

	first := do(t, h, http.MethodPost, "/rides/trip-repeat/arrive", `{}`, "")
	if first.Code != http.StatusOK {
		t.Fatalf("first arrive status = %d, body = %s", first.Code, first.Body.String())
	}
	second := do(t, h, http.MethodPost, "/rides/trip-repeat/arrive", `{}`, "")
	if second.Code != http.StatusOK {
		t.Fatalf("second arrive status = %d, body = %s", second.Code, second.Body.String())
	}

	count := 0
	for _, e := range env.loadEvents(t, "trip-repeat") {
		if e.Type == events.DriverArrived {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("want 1 DriverArrived event, got %d", count)
	}
}

// TestConcurrentCommandsConflict covers racing commands on one trip: 10
// concurrent arrive calls on the same trip all return 200, yet exactly one
// DriverArrived is appended.
func TestConcurrentCommandsConflict(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()
	env.seedDriver(t, "driver-concurrent")

	bookTrip(t, h, "rider-concurrent", "trip-concurrent")
	if rec := assignDriver(t, h, "trip-concurrent", "driver-concurrent"); rec.Code != http.StatusOK {
		t.Fatalf("assign status = %d, body = %s", rec.Code, rec.Body.String())
	}

	const n = 10
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := do(t, h, http.MethodPost, "/rides/trip-concurrent/arrive", `{}`, "")
			codes[i] = rec.Code
		}(i)
	}
	wg.Wait()

	for i, code := range codes {
		if code != http.StatusOK {
			t.Errorf("call %d status = %d, want 200", i, code)
		}
	}

	count := 0
	for _, e := range env.loadEvents(t, "trip-concurrent") {
		if e.Type == events.DriverArrived {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("want 1 DriverArrived event, got %d", count)
	}
}

// bookWithGuest books tripID for riderID with a fresh quote, sending guest as
// x-rider-guest when non-empty, and fails the test unless it returns 200.
func bookWithGuest(t *testing.T, h http.Handler, riderID, tripID, guest string) trip.Trip {
	t.Helper()
	q := getQuote(t, h, riderID)
	body := fmt.Sprintf(`{"tripId":%q,"quoteToken":%q}`, tripID, q.QuoteToken)
	req := httptest.NewRequest(http.MethodPost, "/rides", strings.NewReader(body))
	req.Header.Set("x-rider-id", riderID)
	if guest != "" {
		req.Header.Set("x-rider-guest", guest)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("book status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var tp trip.Trip
	if err := json.Unmarshal(rec.Body.Bytes(), &tp); err != nil {
		t.Fatalf("decode booked trip: %v", err)
	}
	return tp
}

// TestBookCarriesGuestFlag checks that x-rider-guest: true lands on
// RideRequested, the booked trip, and the terminal event's summary.
func TestBookCarriesGuestFlag(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	booked := bookWithGuest(t, h, "rider-guest", "trip-guest", "true")
	if !booked.Guest {
		t.Errorf("booked trip Guest = false, want true")
	}

	rec := do(t, h, http.MethodPost, "/rides/trip-guest/cancel", `{}`, "rider-guest")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", rec.Code, rec.Body.String())
	}

	evs := env.loadEvents(t, "trip-guest")
	if len(evs) != 2 {
		t.Fatalf("want 2 events, got %d", len(evs))
	}
	requested, err := events.Decode[events.RideRequestedData](evs[0])
	if err != nil {
		t.Fatalf("decode RideRequested: %v", err)
	}
	if !requested.Guest {
		t.Errorf("RideRequested.Guest = false, want true")
	}
	cancelled, err := events.Decode[events.RideCancelledData](evs[1])
	if err != nil {
		t.Fatalf("decode RideCancelled: %v", err)
	}
	if !cancelled.Summary.Guest {
		t.Errorf("RideCancelled summary Guest = false, want true")
	}
}

// TestBookMissingGuestHeaderIsFalse checks that a booking without
// x-rider-guest records a non-guest trip.
func TestBookMissingGuestHeaderIsFalse(t *testing.T) {
	env := newTestEnv(t)
	h := env.handler()

	booked := bookWithGuest(t, h, "rider-no-guest", "trip-no-guest", "")
	if booked.Guest {
		t.Errorf("booked trip Guest = true, want false")
	}
	evs := env.loadEvents(t, "trip-no-guest")
	requested, err := events.Decode[events.RideRequestedData](evs[0])
	if err != nil {
		t.Fatalf("decode RideRequested: %v", err)
	}
	if requested.Guest {
		t.Errorf("RideRequested.Guest = true, want false")
	}
}
