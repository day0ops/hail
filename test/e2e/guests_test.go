//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
)

const (
	joinURL = gatewayURL + "/api/join"
	// guestCap mirrors join's GUEST_CAP default.
	guestCap      = 100
	joinAttempts  = 2 * guestCap
	joinMaxConns  = 50
	bookingGuests = 20
	// joinRunTimeout bounds the whole cap run: every attempt passes join's
	// 5/s rate limit once, so 200 attempts need about 40 s.
	joinRunTimeout = 3 * time.Minute
	// assignTimeout covers dispatch's 2 min overall deadline plus polling slack.
	assignTimeout = 150 * time.Second
)

// adminDelete sends DELETE baseURL+path to a port-forwarded admin port and
// decodes the JSON response into out.
func adminDelete(baseURL, path string, out any) error {
	req, err := http.NewRequest(http.MethodDelete, baseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("DELETE %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("DELETE %s: status %d: %.200s", path, resp.StatusCode, body)
	}
	return json.Unmarshal(body, out)
}

// joinAdmin port-forwards join's admin port and returns its base URL. A
// port-forward enters the pod's network namespace, so join's L4 policy,
// which admits only the waypoint and the ingress, does not apply.
func joinAdmin(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("http://127.0.0.1:%d", portForward(t, "rideshare", "join", 9090))
}

// endGuestSession deletes every guest with its history through join's
// admin DELETE /guests and returns how many guests it deleted.
func endGuestSession(adminURL string) (int, error) {
	var out api.GuestsDeleted
	err := adminDelete(adminURL, "/guests", &out)
	return out.Deleted, err
}

// joinCode returns the current join code and guest count, as ops.
func joinCode(t *testing.T, ops rider) api.JoinCode {
	t.Helper()
	var c api.JoinCode
	doJSON(t, ops, http.MethodGet, joinURL+"/code", nil, &c)
	return c
}

// guest is a joined guest rider with its current tokens.
type guest struct {
	rider
	refreshToken string
}

func newGuest(tok api.GuestTokens) guest {
	return guest{
		rider:        rider{username: tok.Guest.Name, sub: tok.Guest.ID, token: tok.AccessToken},
		refreshToken: tok.RefreshToken,
	}
}

// postJSON posts body to url anonymously with client and returns the status,
// response headers and body.
func postJSON(ctx context.Context, client *http.Client, url string, body any) (int, http.Header, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data, err
}

func errorCode(body []byte) string {
	var e httpx.ErrorBody
	_ = json.Unmarshal(body, &e)
	return e.Error.Code
}

// joinOutcome is one join attempt's final answer: tokens on success,
// otherwise the error code.
type joinOutcome struct {
	tokens *api.GuestTokens
	code   string
	err    error
}

// joinUntilFinal joins with code, waiting out each 429 for its Retry-After,
// until join gives a final answer.
func joinUntilFinal(ctx context.Context, client *http.Client, code string) joinOutcome {
	for {
		status, header, body, err := postJSON(ctx, client, joinURL+"/", api.JoinRequest{Code: code})
		if err != nil {
			return joinOutcome{err: err}
		}
		switch status {
		case http.StatusOK:
			var tok api.GuestTokens
			if err := json.Unmarshal(body, &tok); err != nil {
				return joinOutcome{err: fmt.Errorf("decode guest tokens: %w", err)}
			}
			return joinOutcome{tokens: &tok}
		case http.StatusTooManyRequests:
			wait, err := strconv.Atoi(header.Get("Retry-After"))
			if err != nil || wait < 1 {
				return joinOutcome{err: fmt.Errorf("429 with Retry-After %q", header.Get("Retry-After"))}
			}
			select {
			case <-ctx.Done():
				return joinOutcome{err: ctx.Err()}
			case <-time.After(time.Duration(wait) * time.Second):
			}
		default:
			return joinOutcome{code: errorCode(body), err: fmt.Errorf("status %d: %.200s", status, body)}
		}
	}
}

// refreshGuest exchanges g's refresh token through join, returning the
// status, the new tokens on 200 and the error code otherwise.
func refreshGuest(g guest) (int, api.GuestTokens, string, error) {
	status, _, body, err := postJSON(context.Background(), httpClient, joinURL+"/refresh", api.RefreshRequest{RefreshToken: g.refreshToken})
	if err != nil {
		return 0, api.GuestTokens{}, "", err
	}
	if status != http.StatusOK {
		return status, api.GuestTokens{}, errorCode(body), nil
	}
	var tok api.GuestTokens
	if err := json.Unmarshal(body, &tok); err != nil {
		return status, api.GuestTokens{}, "", fmt.Errorf("decode refreshed tokens: %w", err)
	}
	return status, tok, "", nil
}

// bookUntilAssigned quotes and books a ride for g and waits for the first
// state after Requested, which must be DriverAssigned on a guest trip.
func bookUntilAssigned(g guest) (string, error) {
	var q api.QuoteResponse
	if err := request(&g.rider, http.MethodPost, tripURL+"/quotes", api.QuoteRequest{Pickup: pickup, Dropoff: dropoff}, &q); err != nil {
		return "", err
	}
	tripID := uuid.NewString()
	if err := request(&g.rider, http.MethodPost, tripURL+"/rides", api.BookRequest{TripID: tripID, QuoteToken: q.QuoteToken}, nil); err != nil {
		return "", err
	}
	deadline := time.Now().Add(assignTimeout)
	for time.Now().Before(deadline) {
		tr, err := currentTrip(g.rider)
		if err == nil && tr != nil && tr.ID == tripID && tr.State != api.TripRequested {
			if !tr.Guest {
				return tripID, fmt.Errorf("trip %s is not marked guest", tripID)
			}
			if tr.State != api.TripDriverAssigned {
				return tripID, fmt.Errorf("trip %s went from Requested to %s", tripID, tr.State)
			}
			return tripID, nil
		}
		time.Sleep(pollEvery)
	}
	return tripID, fmt.Errorf("trip %s not assigned within %s", tripID, assignTimeout)
}

// TestGuestHeaderCannotBeSpoofed books as a regular rider while sending
// x-rider-guest: true. The gateway overwrites the header from the token, so
// the trip is not a guest trip, and deleting every guest ride leaves its
// history row in place.
func TestGuestHeaderCannotBeSpoofed(t *testing.T) {
	r := demoRider(t, 2)
	if g := decodeClaims(t, r.token).Guest; g != "false" {
		t.Fatalf("%s token guest claim %q, want \"false\"", r.username, g)
	}
	c := connect(t)
	tripID, _, _ := c.book(t, r, withHeader(httpx.RiderGuestHeader, "true"))

	eventually(t, "trip visible to its rider", settleWindow, func() (bool, error) {
		tr, err := currentTrip(r)
		if err != nil {
			return false, err
		}
		return tr != nil && tr.ID == tripID, fmt.Errorf("current trip %+v", tr)
	})
	tr, err := currentTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Guest {
		t.Errorf("trip %s is a guest trip: the forged x-rider-guest won", tripID)
	}
	doJSON(t, r, http.MethodPost, tripURL+"/rides/"+tripID+"/cancel", nil, nil)
	waitIdle(t, r, c.activeRides)
	waitHistoryRow(t, r, tripID, func(h api.HistoryRide) bool { return h.Status == "cancelled" })

	historyAdmin := fmt.Sprintf("http://127.0.0.1:%d", portForward(t, "rideshare", "history-service", 9090))
	var deleted api.HistoryDeleted
	if err := adminDelete(historyAdmin, "/guest-rides", &deleted); err != nil {
		t.Fatal(err)
	}
	if status, _, code, err := historyRide(r, tripID); err != nil || status != http.StatusOK {
		t.Errorf("history row %s after deleting guest rides: status %d %s, err %v; want it kept", tripID, status, code, err)
	}
}

// TestGuestlessTokenRejected asserts a valid, correctly scoped token with no
// guest claim is rejected, so a forged x-rider-guest can never reach a
// backend (claimsToHeaders skips absent claims).
func TestGuestlessTokenRejected(t *testing.T) {
	r := login(t, "test-no-guest", fixturePassword)
	claims := decodeClaims(t, r.token)
	if claims.Guest != "" || claims.Tier != "standard" {
		t.Fatalf("test-no-guest token has guest %q tier %q, want no guest and standard", claims.Guest, claims.Tier)
	}
	for _, url := range []string{queryURL + "/me/trip", historyURL + "/rides"} {
		status, body, err := send(&r, http.MethodGet, url, nil, withHeader(httpx.RiderGuestHeader, "false"))
		if err != nil {
			t.Fatal(err)
		}
		if status != http.StatusForbidden {
			t.Errorf("GET %s with guestless token: status %d, want 403 (body %.200s)", url, status, body)
		}
	}
}

// TestGuests runs the guest lifecycle in order, each step on the guests the
// previous one left: the cap under 200 concurrent joins, twenty of those
// guests booking at once, a guest resuming through refresh, and ending the
// session. Every guest is deleted when the test ends, pass or fail.
func TestGuests(t *testing.T) {
	ops := login(t, "ops", fixturePassword)
	admin := joinAdmin(t)
	t.Cleanup(func() {
		if _, err := endGuestSession(admin); err != nil {
			t.Errorf("clean up guests: %v", err)
		}
	})
	var guests []guest

	t.Run("JoinCapUnder200Attempts", func(t *testing.T) {
		if _, err := endGuestSession(admin); err != nil {
			t.Fatalf("start from zero guests: %v", err)
		}
		jc := joinCode(t, ops)
		if jc.Guests != 0 || jc.Cap != guestCap {
			t.Fatalf("join code reports %d of %d guests, want 0 of %d", jc.Guests, jc.Cap, guestCap)
		}

		ctx, cancel := context.WithTimeout(context.Background(), joinRunTimeout)
		defer cancel()
		// A burst of 200 new connections through kind's host port mapping
		// occasionally stalls one, so the attempts share at most 50.
		client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxConnsPerHost: joinMaxConns, MaxIdleConnsPerHost: joinMaxConns}}
		outcomes := make([]joinOutcome, joinAttempts)
		start := time.Now()
		var wg sync.WaitGroup
		for i := range outcomes {
			wg.Go(func() { outcomes[i] = joinUntilFinal(ctx, client, jc.Code) })
		}
		wg.Wait()

		capped := 0
		var failures []error
		for _, o := range outcomes {
			switch {
			case o.tokens != nil:
				guests = append(guests, newGuest(*o.tokens))
			case o.code == "guest_cap_reached":
				capped++
			default:
				failures = append(failures, o.err)
			}
		}
		t.Logf("%d attempts: %d joined, %d guest_cap_reached, %d other, in %s",
			joinAttempts, len(guests), capped, len(failures), time.Since(start).Round(time.Second))
		if len(guests) != guestCap || capped != joinAttempts-guestCap {
			t.Fatalf("%d joined and %d guest_cap_reached, want %d and %d; other failures: %v",
				len(guests), capped, guestCap, joinAttempts-guestCap, errors.Join(failures...))
		}
		ids := map[string]bool{}
		for _, g := range guests {
			if ids[g.sub] {
				t.Fatalf("guest id %s issued twice", g.sub)
			}
			ids[g.sub] = true
			if claims := decodeClaims(t, g.token); claims.Guest != "true" || claims.Subject != g.sub {
				t.Fatalf("guest token claims guest %q sub %q, want \"true\" and %s", claims.Guest, claims.Subject, g.sub)
			}
		}
		if jc := joinCode(t, ops); jc.Guests != guestCap {
			t.Errorf("join code reports %d guests after the run, want %d", jc.Guests, guestCap)
		}
	})

	t.Run("TwentyGuestsGetDrivers", func(t *testing.T) {
		if len(guests) < bookingGuests {
			t.Fatalf("only %d guests from the cap run", len(guests))
		}
		bookers := guests[:bookingGuests]
		tripIDs := make([]string, len(bookers))
		errs := make([]error, len(bookers))
		start := time.Now()
		var wg sync.WaitGroup
		for i, g := range bookers {
			wg.Go(func() { tripIDs[i], errs[i] = bookUntilAssigned(g) })
		}
		wg.Wait()
		t.Logf("%d guests booked at once, every booking settled in %s", len(bookers), time.Since(start).Round(time.Second))

		// Cancel every booked trip, assigned or not, so none outlives the test.
		for i, g := range bookers {
			if tripIDs[i] == "" {
				continue
			}
			if err := request(&g.rider, http.MethodPost, tripURL+"/rides/"+tripIDs[i]+"/cancel", nil, nil); err != nil {
				t.Errorf("%s: cancel %s: %v", g.username, tripIDs[i], err)
			}
		}
		for i, g := range bookers {
			if errs[i] != nil {
				t.Errorf("%s: %v", g.username, errs[i])
			}
		}
		for i, g := range bookers {
			eventually(t, g.username+" trip cancelled", settleWindow, func() (bool, error) {
				tr, err := currentTrip(g.rider)
				if err != nil {
					return false, err
				}
				return tr != nil && tr.ID == tripIDs[i] && tr.State == api.TripCancelled, fmt.Errorf("current trip %+v", tr)
			})
		}
	})

	t.Run("GuestResumeRefresh", func(t *testing.T) {
		if len(guests) == 0 {
			t.Fatal("no guests from the cap run")
		}
		g := guests[0]
		status, tok, code, err := refreshGuest(g)
		if err != nil || status != http.StatusOK {
			t.Fatalf("refresh %s: status %d %s, err %v", g.username, status, code, err)
		}
		resumed := newGuest(tok)
		if resumed.sub != g.sub || resumed.username != g.username || resumed.refreshToken == "" {
			t.Fatalf("refresh resumed %s (%s), want the same guest %s (%s) with a refresh token", resumed.username, resumed.sub, g.username, g.sub)
		}
		if claims := decodeClaims(t, resumed.token); claims.Subject != g.sub || claims.Guest != "true" {
			t.Fatalf("refreshed token claims sub %q guest %q, want %s and \"true\"", claims.Subject, claims.Guest, g.sub)
		}
		guests[0] = resumed

		// The ride cancelled in the booking step is still theirs after resuming.
		eventually(t, g.username+" sees their cancelled ride", historySettle, func() (bool, error) {
			page, err := historyPage(resumed.rider, "", maxHistoryLimit)
			if err != nil {
				return false, err
			}
			return len(page.Rides) == 1 && page.Rides[0].Status == "cancelled", fmt.Errorf("history %+v", page.Rides)
		})
	})

	t.Run("EndSessionRemovesGuestsAndHistory", func(t *testing.T) {
		if len(guests) == 0 {
			t.Fatal("no guests from the cap run")
		}
		g := guests[0]
		demo := demoRider(t, 1)
		before := allHistory(t, demo)

		n, err := endGuestSession(admin)
		if err != nil {
			t.Fatal(err)
		}
		if n != guestCap {
			t.Errorf("ending the session deleted %d guests, want %d", n, guestCap)
		}
		if jc := joinCode(t, ops); jc.Guests != 0 {
			t.Errorf("join code reports %d guests after ending the session, want 0", jc.Guests)
		}

		status, _, code, err := refreshGuest(g)
		if err != nil || status != http.StatusUnauthorized || code != "session_ended" {
			t.Errorf("refresh after session end: status %d %q, err %v; want 401 session_ended", status, code, err)
		}
		page, err := historyPage(g.rider, "", maxHistoryLimit)
		if err != nil {
			t.Fatalf("history with the deleted guest's still-valid token: %v", err)
		}
		if len(page.Rides) != 0 {
			t.Errorf("deleted guest still has %d rides", len(page.Rides))
		}

		after := allHistory(t, demo)
		tripIDs := func(rides []api.HistoryRide) []string {
			ids := make([]string, len(rides))
			for i, r := range rides {
				ids[i] = r.TripID
			}
			return ids
		}
		if !slices.Equal(tripIDs(before), tripIDs(after)) {
			t.Errorf("%s's history changed across the session end: %d rides before, %d after", demo.username, len(before), len(after))
		}
	})
}
