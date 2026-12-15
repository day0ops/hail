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

// bookRide quotes and books a ride for r. The trip id is chosen before the
// booking is sent, so it is returned even when the booking fails: a
// timed-out POST may still have landed.
func bookRide(r rider, opts ...func(*http.Request)) (string, error) {
	var q api.QuoteResponse
	if err := request(&r, http.MethodPost, tripURL+"/quotes", api.QuoteRequest{Pickup: pickup, Dropoff: dropoff}, &q, opts...); err != nil {
		return "", err
	}
	tripID := uuid.NewString()
	return tripID, request(&r, http.MethodPost, tripURL+"/rides", api.BookRequest{TripID: tripID, QuoteToken: q.QuoteToken}, nil, opts...)
}

// cancelTrip cancels tripID as r. A 409 means the trip has moved past
// cancelling (started or ended), which is not an error here.
func cancelTrip(r rider, tripID string) error {
	status, body, err := send(&r, http.MethodPost, tripURL+"/rides/"+tripID+"/cancel", nil)
	if err != nil {
		return err
	}
	if status/100 != 2 && status != http.StatusConflict {
		return fmt.Errorf("cancel %s: status %d: %.200s", tripID, status, body)
	}
	return nil
}

// cancelBooking cancels the trip r booked as tripID once /me/trip shows it,
// so a booking whose POST timed out but still landed is not left behind,
// and waits for the trip to end.
func cancelBooking(r rider, tripID string) error {
	deadline := time.Now().Add(settleWindow)
	for {
		tr, err := currentTrip(r)
		switch {
		case err != nil:
		case tr == nil || tr.ID != tripID:
			err = fmt.Errorf("current trip %+v", tr)
		case tr.State.Terminal():
			return nil
		default:
			err = cancelTrip(r, tripID)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: trip %s not ended within %s (last: %v)", r.username, tripID, settleWindow, err)
		}
		time.Sleep(pollEvery)
	}
}

// bookAndCancel books a ride for r once r is idle, cancels it at once and
// waits for its cancelled history row. Cancelled rides need no driver.
func bookAndCancel(t *testing.T, c cluster, r rider, opts ...func(*http.Request)) string {
	t.Helper()
	waitIdle(t, r, c.activeRides)
	tripID, err := bookRide(r, opts...)
	if tripID != "" {
		if cerr := cancelBooking(r, tripID); err == nil && cerr != nil {
			err = cerr
		}
	}
	if err != nil {
		t.Fatalf("%s: book and cancel: %v", r.username, err)
	}
	waitHistoryRow(t, r, tripID, func(h api.HistoryRide) bool { return h.Status == "cancelled" })
	return tripID
}

// bookUntilAssigned books a ride for g and waits for the first state after
// Requested, which must be DriverAssigned on a guest trip. The trip id is
// returned whenever a booking was sent.
func bookUntilAssigned(g guest) (string, error) {
	tripID, err := bookRide(g.rider)
	if err != nil {
		return tripID, err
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
// the trip is not a guest trip. TestEndSession checks that such a ride
// survives the guest-ride deletion.
func TestGuestHeaderCannotBeSpoofed(t *testing.T) {
	r := demoRider(t, 2)
	if g := decodeClaims(t, r.token).Guest; g != "false" {
		t.Fatalf("%s token guest claim %q, want \"false\"", r.username, g)
	}
	c := connect(t)
	tripID, _, _ := c.book(t, r, withHeader(httpx.RiderGuestHeader, "true"))
	t.Cleanup(func() {
		if err := cancelBooking(r, tripID); err != nil {
			t.Error(err)
		}
	})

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
	ops := opsRider(t)
	var guests []guest
	t.Cleanup(func() { deleteGuests(t, guests) })

	t.Run("JoinCapUnder200Attempts", func(t *testing.T) {
		requireNoGuests(t, ops)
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
		// Cancel every booking, assigned or not, so none outlives the step.
		t.Cleanup(func() {
			for i, g := range bookers {
				if tripIDs[i] == "" {
					continue
				}
				if err := cancelBooking(g.rider, tripIDs[i]); err != nil {
					t.Error(err)
				}
			}
		})
		start := time.Now()
		var wg sync.WaitGroup
		for i, g := range bookers {
			wg.Go(func() { tripIDs[i], errs[i] = bookUntilAssigned(g) })
		}
		wg.Wait()
		t.Logf("%d guests booked at once, every booking settled in %s", len(bookers), time.Since(start).Round(time.Second))
		for i, g := range bookers {
			if errs[i] != nil {
				t.Errorf("%s: %v", g.username, errs[i])
			}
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
		skipUnderLockdown(t)
		if len(guests) == 0 {
			t.Fatal("no guests from the cap run")
		}
		demo := demoRider(t, 1)
		before := allHistory(t, demo)
		// Guest access tokens last 5 minutes. Fresh ones outlive the
		// session end, so every deleted guest can still read its history.
		for i, g := range guests {
			guests[i] = refreshedGuest(t, g)
		}

		res := endSession(t, ops)
		if res.GuestsDeleted != guestCap {
			t.Errorf("ending the session deleted %d guests, want %d", res.GuestsDeleted, guestCap)
		}
		if jc := joinCode(t, ops); jc.Guests != 0 {
			t.Errorf("join code reports %d guests after ending the session, want 0", jc.Guests)
		}
		for _, g := range guests {
			status, _, code, err := refreshGuest(g)
			if err != nil || status != http.StatusUnauthorized || code != "session_ended" {
				t.Errorf("%s: refresh after session end: status %d %q, err %v; want 401 session_ended", g.username, status, code, err)
			}
			page, err := historyPage(g.rider, "", maxHistoryLimit)
			if err != nil {
				t.Fatalf("%s: history with the deleted guest's still-valid token: %v", g.username, err)
			}
			if len(page.Rides) != 0 {
				t.Errorf("deleted guest %s still has %d rides", g.username, len(page.Rides))
			}
		}

		after := allHistory(t, demo)
		if !slices.Equal(tripIDs(before), tripIDs(after)) {
			t.Errorf("%s's history changed across the session end: %d rides before, %d after", demo.username, len(before), len(after))
		}
	})
}

// tripIDs lists the trip ids of rides, in order.
func tripIDs(rides []api.HistoryRide) []string {
	ids := make([]string, len(rides))
	for i, r := range rides {
		ids[i] = r.TripID
	}
	return ids
}

// refreshedGuest returns g with fresh tokens from join's refresh.
func refreshedGuest(t *testing.T, g guest) guest {
	t.Helper()
	status, tok, code, err := refreshGuest(g)
	if err != nil || status != http.StatusOK {
		t.Fatalf("refresh %s: status %d %s, err %v", g.username, status, code, err)
	}
	return newGuest(tok)
}

// joinGuest joins as a new guest with the current code, which it reads as
// ops, and deletes the guest when the test ends.
func joinGuest(t *testing.T, ops rider) guest {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	o := joinUntilFinal(ctx, httpClient, joinCode(t, ops).Code)
	if o.tokens == nil {
		t.Fatalf("join: %v", o.err)
	}
	g := newGuest(*o.tokens)
	t.Cleanup(func() { deleteGuests(t, []guest{g}) })
	return g
}

// deleteMe sends DELETE /api/join/me as r and returns the status and the
// error code.
func deleteMe(r *rider) (int, string, error) {
	status, body, err := send(r, http.MethodDelete, joinURL+"/me", nil)
	return status, errorCode(body), err
}

// selfDelete deletes g through join's public DELETE /me, refreshing g's
// tokens first when its access token has expired. A guest whose session
// has already ended counts as deleted.
func selfDelete(g guest) error {
	status, code, err := deleteMe(&g.rider)
	if err != nil {
		return err
	}
	if status == http.StatusUnauthorized {
		rs, tok, rcode, err := refreshGuest(g)
		switch {
		case err != nil:
			return err
		case rs == http.StatusUnauthorized && rcode == "session_ended":
			return nil
		case rs != http.StatusOK:
			return fmt.Errorf("refresh %s: status %d %s", g.username, rs, rcode)
		}
		r := newGuest(tok).rider
		if status, code, err = deleteMe(&r); err != nil {
			return err
		}
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("delete %s: status %d %s", g.username, status, code)
	}
	return nil
}

// deleteGuests deletes every guest through join's public self-delete, which
// works under the lock-down; join's admin port admits only ops-api.
func deleteGuests(t *testing.T, guests []guest) {
	t.Helper()
	for _, g := range guests {
		if err := selfDelete(g); err != nil {
			t.Errorf("clean up guest: %v", err)
		}
	}
}

// requireNoGuests makes sure no guest has joined, ending the session
// through ops-api when some have. Under the lock-down ending the session
// would revert it, so leftover guests fail the test instead.
func requireNoGuests(t *testing.T, ops rider) {
	t.Helper()
	n := joinCode(t, ops).Guests
	switch {
	case n == 0:
		return
	case lockedDown():
		t.Fatalf("%d guests joined before the test; end the session (POST /api/ops/end-session) before a lock-down run", n)
	}
	t.Logf("ending the session to clear %d leftover guests", n)
	endSession(t, ops)
	if n := joinCode(t, ops).Guests; n != 0 {
		t.Fatalf("%d guests left after ending the session", n)
	}
}

// TestGuestSelfDelete has a guest who has ridden delete itself: its
// history goes and it can no longer refresh. A regular rider cannot delete
// itself, even with a forged guest header, nor can an anonymous caller.
func TestGuestSelfDelete(t *testing.T) {
	ops := opsRider(t)
	c := connect(t)
	g := joinGuest(t, ops)
	tripID := bookAndCancel(t, c, g.rider)

	if status, code, err := deleteMe(&g.rider); err != nil || status != http.StatusNoContent {
		t.Fatalf("guest DELETE /me: status %d %q, err %v; want 204", status, code, err)
	}
	if status, _, code, err := refreshGuest(g); err != nil || status != http.StatusUnauthorized || code != "session_ended" {
		t.Errorf("refresh after self-delete: status %d %q, err %v; want 401 session_ended", status, code, err)
	}
	if page, err := historyPage(g.rider, "", maxHistoryLimit); err != nil || len(page.Rides) != 0 {
		t.Errorf("history after self-delete: %d rides, err %v; want none (ride %s gone)", len(page.Rides), err, tripID)
	}

	demo := demoRider(t, 2)
	for _, forged := range []string{"", "true"} {
		var opts []func(*http.Request)
		if forged != "" {
			opts = append(opts, withHeader(httpx.RiderGuestHeader, forged))
		}
		status, body, err := send(&demo, http.MethodDelete, joinURL+"/me", nil, opts...)
		if err != nil || status != http.StatusForbidden || errorCode(body) != "not_guest" {
			t.Errorf("%s DELETE /me (x-rider-guest %q): status %d %q, err %v; want 403 not_guest", demo.username, forged, status, errorCode(body), err)
		}
	}
	if status, _, err := deleteMe(nil); err != nil || status != http.StatusUnauthorized {
		t.Errorf("anonymous DELETE /me: status %d, err %v; want 401", status, err)
	}
}

const (
	// wrongCodeAttempts is enough wrong codes at once to exceed join's
	// per-IP wrong-code burst of 50.
	wrongCodeAttempts = 300
	// wrongCodeConns kept-alive connections send them back to back, far
	// faster than the 50/s refill: a burst of new connections through
	// kind's host port mapping occasionally stalls one.
	wrongCodeConns = 10
)

// TestInvalidCodesThrottled sends a burst of wrong join codes: join turns
// some away with 429 rate_limited and a Retry-After, the rest with 403
// invalid_code. The drained IP then gets 429 even for the right code, which
// joins once the Retry-After has passed.
func TestInvalidCodesThrottled(t *testing.T) {
	ops := opsRider(t)
	code := joinCode(t, ops).Code
	wrong := "X" + code[1:]
	if code[0] == 'X' {
		wrong = "Y" + code[1:]
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxConnsPerHost: wrongCodeConns, MaxIdleConnsPerHost: wrongCodeConns}}
	type answer struct {
		status     int
		code       string
		retryAfter string
		err        error
	}
	answers := make([]answer, wrongCodeAttempts)
	var wg sync.WaitGroup
	for w := range wrongCodeConns {
		wg.Go(func() {
			for i := w; i < len(answers); i += wrongCodeConns {
				status, header, body, err := postJSON(ctx, client, joinURL+"/", api.JoinRequest{Code: wrong})
				answers[i] = answer{status: status, code: errorCode(body), err: err}
				if err == nil {
					answers[i].retryAfter = header.Get("Retry-After")
				}
			}
		})
	}
	wg.Wait()

	invalid, limited := 0, 0
	for _, a := range answers {
		switch {
		case a.err != nil:
			t.Errorf("wrong code: %v", a.err)
		case a.status == http.StatusForbidden && a.code == "invalid_code":
			invalid++
		case a.status == http.StatusTooManyRequests && a.code == "rate_limited":
			limited++
			if n, err := strconv.Atoi(a.retryAfter); err != nil || n < 1 {
				t.Errorf("429 with Retry-After %q, want whole seconds", a.retryAfter)
			}
		default:
			t.Errorf("wrong code: status %d %q, want 403 invalid_code or 429 rate_limited", a.status, a.code)
		}
	}
	t.Logf("%d wrong codes: %d invalid_code, %d rate_limited", wrongCodeAttempts, invalid, limited)
	if limited == 0 {
		t.Errorf("no wrong code was rate limited")
	}

	// A token comes back every 200 ms, so keep the bucket empty with wrong
	// codes and send the right code straight after a 429.
	var retryAfter string
	for attempt := 1; retryAfter == ""; attempt++ {
		if attempt > 5 {
			t.Fatal("the right code from the drained IP joined in every attempt; want 429 rate_limited")
		}
		if status, _, _, err := postJSON(ctx, client, joinURL+"/", api.JoinRequest{Code: wrong}); err != nil || status != http.StatusTooManyRequests {
			continue
		}
		status, header, body, err := postJSON(ctx, httpClient, joinURL+"/", api.JoinRequest{Code: code})
		switch {
		case err != nil:
			t.Fatalf("right code from the drained IP: %v", err)
		case status == http.StatusTooManyRequests && errorCode(body) == "rate_limited":
			retryAfter = header.Get("Retry-After")
		case status == http.StatusOK:
			t.Logf("attempt %d: the bucket refilled before the right code", attempt)
			keepGuest(t, body)
		default:
			t.Fatalf("right code from the drained IP: status %d %q; want 429 rate_limited", status, errorCode(body))
		}
	}
	wait, err := strconv.Atoi(retryAfter)
	if err != nil || wait < 1 {
		t.Fatalf("429 with Retry-After %q, want whole seconds", retryAfter)
	}
	time.Sleep(time.Duration(wait) * time.Second)
	status, _, body, err := postJSON(ctx, httpClient, joinURL+"/", api.JoinRequest{Code: code})
	if err != nil || status != http.StatusOK {
		t.Fatalf("right code after the Retry-After: status %d %q, err %v; want 200", status, errorCode(body), err)
	}
	keepGuest(t, body)
}

// keepGuest decodes a join's guest tokens and deletes the guest when the
// test ends.
func keepGuest(t *testing.T, body []byte) {
	t.Helper()
	var tok api.GuestTokens
	if err := json.Unmarshal(body, &tok); err != nil {
		t.Fatalf("decode guest tokens: %v", err)
	}
	t.Cleanup(func() { deleteGuests(t, []guest{newGuest(tok)}) })
}
