//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
)

const (
	historyURL = gatewayURL + "/api/history"
	// historySettle bounds how long a finished trip's history row may lag
	// behind the trip, including a payment captured after the ride ends.
	historySettle = 30 * time.Second
	// seedsPerRider is how many rides migration 00002_seed_history.sql
	// seeds for each of demo-rider-1, demo-rider-2 and ops.
	seedsPerRider   = 15
	maxHistoryLimit = 50
)

// historyPage fetches one page of r's ride history after cursor.
func historyPage(r rider, cursor string, limit int) (api.HistoryPage, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page api.HistoryPage
	err := request(&r, http.MethodGet, historyURL+"/rides?"+q.Encode(), nil, &page)
	return page, err
}

// allHistory pages through r's whole ride history, newest first, failing
// the test if a page repeats a ride or breaks the newest-first order.
func allHistory(t *testing.T, r rider) []api.HistoryRide {
	t.Helper()
	var (
		rides  []api.HistoryRide
		cursor string
	)
	seen := map[string]bool{}
	for {
		page, err := historyPage(r, cursor, maxHistoryLimit)
		if err != nil {
			t.Fatalf("history of %s: %v", r.username, err)
		}
		for _, ride := range page.Rides {
			if seen[ride.TripID] {
				t.Fatalf("history of %s lists %s twice", r.username, ride.TripID)
			}
			seen[ride.TripID] = true
			if n := len(rides); n > 0 && ride.EndedAt.After(rides[n-1].EndedAt) {
				t.Fatalf("history of %s not newest first: %s ended %s after %s ended %s",
					r.username, ride.TripID, ride.EndedAt, rides[n-1].TripID, rides[n-1].EndedAt)
			}
			rides = append(rides, ride)
		}
		if page.NextCursor == "" {
			return rides
		}
		cursor = page.NextCursor
	}
}

// historyRide fetches one ride of r's history and returns the status with
// the ride on 200 or the error code otherwise.
func historyRide(r rider, tripID string) (int, api.HistoryRide, string, error) {
	status, body, err := send(&r, http.MethodGet, historyURL+"/rides/"+url.PathEscape(tripID), nil)
	if err != nil {
		return 0, api.HistoryRide{}, "", err
	}
	if status != http.StatusOK {
		var e httpx.ErrorBody
		_ = json.Unmarshal(body, &e)
		return status, api.HistoryRide{}, e.Error.Code, nil
	}
	var ride api.HistoryRide
	if err := json.Unmarshal(body, &ride); err != nil {
		return status, api.HistoryRide{}, "", fmt.Errorf("decode ride %s: %w", tripID, err)
	}
	return status, ride, "", nil
}

// waitHistoryRow waits for tripID's history row to satisfy ok and returns it.
func waitHistoryRow(t *testing.T, r rider, tripID string, ok func(api.HistoryRide) bool) api.HistoryRide {
	t.Helper()
	var row api.HistoryRide
	eventually(t, "history row for "+tripID, historySettle, func() (bool, error) {
		status, ride, code, err := historyRide(r, tripID)
		if err != nil {
			return false, err
		}
		if status != http.StatusOK {
			return false, fmt.Errorf("status %d %s", status, code)
		}
		row = ride
		return ok(ride), fmt.Errorf("row status %q payment %q", ride.Status, ride.PaymentStatus)
	})
	return row
}

// TestHistoryRowAfterRide completes a ride and checks its history row
// carries the outcome, the quoted fare, the duration and the captured
// payment, and leads the rider's history.
func TestHistoryRowAfterRide(t *testing.T) {
	r := demoRider(t, 1)
	c := connect(t)
	tripID, _, fare := c.book(t, r)
	final, _ := c.follow(t, r, tripID, rideDeadline, nil)
	c.settled(t, r, final)

	row := waitHistoryRow(t, r, tripID, func(h api.HistoryRide) bool {
		return h.Status == "completed" && h.PaymentStatus == "paid"
	})
	if row.FareCents != fare || row.Currency == "" || row.PricingVersion == "" {
		t.Errorf("fare %d %q (pricing %q), want the quoted %d cents", row.FareCents, row.Currency, row.PricingVersion, fare)
	}
	if row.DurationSeconds <= 0 || row.DistanceMeters <= 0 || row.StartedAt == nil {
		t.Errorf("duration %ds, distance %dm, startedAt %v: want a driven ride", row.DurationSeconds, row.DistanceMeters, row.StartedAt)
	}
	if row.Driver == nil || row.Driver.Name == "" || row.Driver.Plate == "" {
		t.Errorf("driver %+v, want the assigned driver", row.Driver)
	}
	if row.ProviderRef == "" {
		t.Errorf("paid ride has no providerRef")
	}
	if row.Pickup.Label != pickup.Label || row.Dropoff.Label != dropoff.Label {
		t.Errorf("places %q -> %q, want %q -> %q", row.Pickup.Label, row.Dropoff.Label, pickup.Label, dropoff.Label)
	}

	page, err := historyPage(r, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rides) != 1 || page.Rides[0].TripID != tripID || page.NextCursor == "" {
		t.Errorf("first page of one: %+v, want %s with a next cursor", page, tripID)
	}
}

// TestCancelledAndNoDriverInHistory cancels a fresh booking and checks it
// lands in history uncharged with its quoted fare, next to the rider's
// seeded no-driver ride.
func TestCancelledAndNoDriverInHistory(t *testing.T) {
	r := demoRider(t, 2)
	c := connect(t)
	tripID, _, fare := c.book(t, r)
	doJSON(t, r, http.MethodPost, tripURL+"/rides/"+tripID+"/cancel", nil, nil)
	waitIdle(t, r, c.activeRides)

	row := waitHistoryRow(t, r, tripID, func(h api.HistoryRide) bool { return h.Status == "cancelled" })
	if row.PaymentStatus != "none" || row.ProviderRef != "" {
		t.Errorf("cancelled ride payment %q ref %q, want none", row.PaymentStatus, row.ProviderRef)
	}
	if row.FareCents != fare {
		t.Errorf("cancelled ride fare %d, want the quoted %d", row.FareCents, fare)
	}

	var noDriver *api.HistoryRide
	for _, h := range allHistory(t, r) {
		if h.Status == "no_driver" {
			noDriver = &h
			break
		}
	}
	if noDriver == nil {
		t.Fatalf("no no_driver ride in %s's history", r.username)
	}
	if noDriver.Driver != nil || noDriver.PaymentStatus != "none" || noDriver.StartedAt != nil {
		t.Errorf("no_driver ride %s: driver %+v, payment %q, startedAt %v; want none of them", noDriver.TripID, noDriver.Driver, noDriver.PaymentStatus, noDriver.StartedAt)
	}
}

// TestSeededHistoryVisible checks every demo rider sees their seeded rides
// through cursor pagination.
func TestSeededHistoryVisible(t *testing.T) {
	for _, username := range []string{"demo-rider-1", "demo-rider-2", "ops"} {
		t.Run(username, func(t *testing.T) {
			r := login(t, username, fixturePassword)
			seeded := 0
			for _, h := range allHistory(t, r) {
				if strings.HasPrefix(h.TripID, "seed-"+username+"-") {
					seeded++
				}
			}
			if seeded < seedsPerRider {
				t.Errorf("%s sees %d seeded rides, want at least %d (stale cluster DB? reinstall)", username, seeded, seedsPerRider)
			}
		})
	}
}

// TestHistoryScopedToRider checks a rider cannot read another rider's ride,
// even when forging the rider id header.
func TestHistoryScopedToRider(t *testing.T) {
	const ride = "seed-demo-rider-1-1"
	owner, other := demoRider(t, 1), demoRider(t, 2)

	if status, _, code, err := historyRide(owner, ride); err != nil || status != http.StatusOK {
		t.Fatalf("owner GET %s: status %d %s, err %v", ride, status, code, err)
	}
	if status, _, code, err := historyRide(other, ride); err != nil || status != http.StatusNotFound || code != "not_found" {
		t.Errorf("other rider GET %s: status %d %q, err %v; want 404 not_found", ride, status, code, err)
	}
	status, body, err := send(&other, http.MethodGet, historyURL+"/rides/"+ride, nil, withHeader("x-rider-id", owner.sub))
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusNotFound {
		t.Errorf("other rider GET %s with forged x-rider-id: status %d, want 404 (body %.200s)", ride, status, body)
	}
	for _, h := range allHistory(t, other) {
		if strings.HasPrefix(h.TripID, "seed-demo-rider-1-") {
			t.Errorf("%s's history lists %s", other.username, h.TripID)
		}
	}
}
