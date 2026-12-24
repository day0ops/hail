//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	// guestRideBound is past spec 11's worst-case trip of about 25 min: a
	// ride still open then is stuck.
	guestRideBound = 30 * time.Minute
	loadPollEvery  = 5 * time.Second
)

// TestGuestBookingLoad fills the session with HAIL_GUEST_LOAD guests, has
// each book one ride at once, and checks that every ride ends in its guest's
// history as completed or no_driver, with no 5xx at ingress. At the guest cap
// it also checks that one more guest is told the session is full. It ends the
// session when done, pass or fail.
func TestGuestBookingLoad(t *testing.T) {
	load := os.Getenv("HAIL_GUEST_LOAD")
	if load == "" {
		t.Skip("set HAIL_GUEST_LOAD to the number of guests")
	}
	n, err := strconv.Atoi(load)
	if err != nil || n < 1 || n > guestCap {
		t.Fatalf("HAIL_GUEST_LOAD %q, want 1 to %d", load, guestCap)
	}
	skipUnderLockdown(t)

	ops := opsRider(t)
	requireNoGuests(t, ops)
	waitTripsFlowing(t, ops)
	before := ingress5xx(t)
	code := joinCode(t, ops).Code
	var guests []guest
	t.Cleanup(func() {
		if res := endSession(t, ops); res.GuestsDeleted != len(guests) {
			t.Errorf("ending the session deleted %d guests, want %d", res.GuestsDeleted, len(guests))
		}
		if left := joinCode(t, ops).Guests; left != 0 {
			t.Errorf("%d guests left after ending the session", left)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), joinRunTimeout)
	defer cancel()
	start := time.Now()
	var failures []error
	for _, o := range joinAtOnce(ctx, code, n) {
		if o.tokens == nil {
			failures = append(failures, o.err)
			continue
		}
		guests = append(guests, newGuest(*o.tokens))
	}
	t.Logf("%d of %d guests joined in %s", len(guests), n, time.Since(start).Round(time.Second))
	if len(failures) > 0 {
		t.Fatalf("%d joins failed: %v", len(failures), errors.Join(failures...))
	}
	if n == guestCap {
		if o := joinUntilFinal(ctx, httpClient, code); o.code != "guest_cap_reached" {
			t.Errorf("guest %d: joined %t, code %q, err %v; want guest_cap_reached", n+1, o.tokens != nil, o.code, o.err)
		}
	} else {
		t.Logf("the full-session check needs HAIL_GUEST_LOAD=%d", guestCap)
	}

	start = time.Now()
	ended := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i, g := range guests {
		wg.Go(func() {
			ended[i], errs[i] = rideToHistory(g)
			t.Logf("%s: %s after %s", g.username, ended[i], time.Since(start).Round(time.Second))
		})
	}
	wg.Wait()
	counts := map[string]int{}
	for i, g := range guests {
		counts[ended[i]]++
		switch {
		case errs[i] != nil:
			t.Errorf("%s: %v", g.username, errs[i])
		case ended[i] != "completed" && ended[i] != "no_driver":
			t.Errorf("%s: ride ended %q, want completed or no_driver", g.username, ended[i])
		}
	}
	t.Logf("%d rides in %s: %d completed, %d no_driver, %d other",
		n, time.Since(start).Round(time.Second), counts["completed"], counts["no_driver"], n-counts["completed"]-counts["no_driver"])

	// Read before the session ends: its reset restarts services.
	if after := ingress5xx(t); after != before {
		t.Errorf("ingress 5xx count went from %d to %d", before, after)
	}
}

// rideToHistory books a ride for g and returns the status its history row
// ends with. The row appears only once the ride is over.
func rideToHistory(g guest) (string, error) {
	tripID, err := bookRide(g.rider)
	if err != nil {
		return "not booked", err
	}
	var last error
	for deadline := time.Now().Add(guestRideBound); time.Now().Before(deadline); time.Sleep(loadPollEvery) {
		status, ride, code, err := historyRide(g.rider, tripID)
		switch {
		case err != nil:
			last = err
		case status == http.StatusOK:
			return ride.Status, nil
		case status == http.StatusUnauthorized:
			// Guest access tokens last 5 minutes.
			rs, tok, rcode, err := refreshGuest(g)
			if err != nil || rs != http.StatusOK {
				last = fmt.Errorf("refresh: status %d %s, err %v", rs, rcode, err)
				continue
			}
			g = newGuest(tok)
		default:
			last = fmt.Errorf("history status %d %s", status, code)
		}
	}
	return "stuck", fmt.Errorf("trip %s not in history within %s (last: %w)", tripID, guestRideBound, last)
}
