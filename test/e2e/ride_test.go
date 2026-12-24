//go:build e2e

// Package e2e drives the deployed ride loop through the public kgateway
// ingress at http://localhost:8080 with real Keycloak tokens, against the kind
// cluster created by `make up`. Scenarios, reset and end session go through
// ops-api on the same ingress. Port-forwards reach only NATS, to read
// internal state (KV buckets, RIDES) the public API does not expose, and
// Keycloak itself.
package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
)

const (
	// gatewayURL is the kind cluster's public ingress, mapped to the host.
	gatewayURL = "http://localhost:8080"
	tripURL    = gatewayURL + "/api/trips"
	queryURL   = gatewayURL + "/api/query"

	tripDeploy   = "deploy/trip-service"
	pollEvery    = 500 * time.Millisecond
	settleWindow = 15 * time.Second
)

// kubeContext is the kubectl context of the cluster hack/up.sh creates.
func kubeContext() string {
	if c := os.Getenv("KUBE_CONTEXT"); c != "" {
		return c
	}
	return "kind-hail"
}

// portForward runs `kubectl port-forward` to svc:remotePort in ns on a free
// local port and returns that port. The forward is stopped on test cleanup.
func portForward(t *testing.T, ns, svc string, remotePort int) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free port: %v", err)
	}
	local := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "kubectl", "--context", kubeContext(), "-n", ns,
		"port-forward", "svc/"+svc, fmt.Sprintf("%d:%d", local, remotePort))
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start port-forward to %s/%s: %v", ns, svc, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		cancel()
		<-exited
	})

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			t.Fatalf("port-forward to %s/%s exited (is the cluster up? run `make up`): %s", ns, svc, stderr.String())
		default:
		}
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", local), time.Second); err == nil {
			_ = c.Close()
			return local
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("port-forward to %s/%s not ready: %s", ns, svc, stderr.String())
	return 0
}

type tripView struct {
	ID            string        `json:"id"`
	State         api.TripState `json:"state"`
	DriverID      string        `json:"driverId"`
	PaymentStatus string        `json:"paymentStatus"`
	Guest         bool          `json:"guest"`
}

type riderView struct {
	Trip *tripView `json:"trip"`
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

// rider is a fixture user with a Keycloak access token. sub is the id the
// gateway forwards as x-rider-id, so it is also the rider's key in NATS KV.
type rider struct {
	username string
	sub      string
	token    string
}

// login signs username in through the gateway's /auth route.
func login(t *testing.T, username, password string) rider {
	t.Helper()
	token := keycloakToken(t, gatewayURL, username, password)
	return rider{username: username, sub: decodeClaims(t, token).Subject, token: token}
}

// demoRider returns a demo fixture rider. The rider-simulator drives
// every sim-rider-NN user continuously, so the suite must never use those.
func demoRider(t *testing.T, n int) rider {
	return login(t, fmt.Sprintf("demo-rider-%d", n), fixturePassword)
}

// send sends a request as r (anonymous when nil) and returns the status and
// body. opts adjust the request before it is sent.
func send(r *rider, method, url string, body any, opts ...func(*http.Request)) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, fmt.Errorf("new request: %w", err)
	}
	if r != nil {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(req)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, nil
}

// request sends a request as r and decodes a 2xx JSON response into out
// (when non-nil).
func request(r *rider, method, url string, body, out any, opts ...func(*http.Request)) error {
	status, data, err := send(r, method, url, body, opts...)
	if err != nil {
		return err
	}
	if status/100 != 2 {
		return fmt.Errorf("%s %s: status %d: %s", method, url, status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode %q: %w", method, url, data, err)
		}
	}
	return nil
}

// doJSON is request that fails the test on any error.
func doJSON(t *testing.T, r rider, method, url string, body, out any, opts ...func(*http.Request)) {
	t.Helper()
	if err := request(&r, method, url, body, out, opts...); err != nil {
		t.Fatal(err)
	}
}

func withHeader(k, v string) func(*http.Request) {
	return func(req *http.Request) { req.Header.Set(k, v) }
}

func currentTrip(r rider) (*tripView, error) {
	var v riderView
	if err := request(&r, http.MethodGet, queryURL+"/me/trip", nil, &v); err != nil {
		return nil, err
	}
	return v.Trip, nil
}

// keyAbsent reports whether key is gone, or (when heldBy is non-empty) held
// by a trip other than heldBy.
func keyAbsent(ctx context.Context, kvb jetstream.KeyValue, key, heldBy string) (bool, error) {
	e, err := kvb.Get(ctx, key)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if heldBy != "" && string(e.Value()) != heldBy {
		return true, nil
	}
	return false, errors.New("key still held")
}

// waitIdle lets an active ride left by an earlier run finish and release
// active_rides/<rider>, so the rider can book again.
func waitIdle(t *testing.T, r rider, activeRides jetstream.KeyValue) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(leftoverRideBound)
	for time.Now().Before(deadline) {
		tr, err := currentTrip(r)
		if err == nil && (tr == nil || tr.State.Terminal()) {
			if ok, _ := keyAbsent(ctx, activeRides, r.sub, ""); ok {
				return
			}
		}
		if tr != nil && !tr.State.Terminal() {
			t.Logf("rider %s has active trip %s (%s) from an earlier run, waiting", r.username, tr.ID, tr.State)
		}
		time.Sleep(5 * time.Second)
	}
	t.Fatalf("rider %s still has an active ride after %s; cancel it or wait for it to expire (active_rides TTL 30m)", r.username, leftoverRideBound)
}

func eventually(t *testing.T, what string, timeout time.Duration, ok func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last error
	for {
		done, err := ok()
		if done {
			return
		}
		last = err
		if time.Now().After(deadline) {
			t.Fatalf("%s: not satisfied within %s (last: %v)", what, timeout, last)
		}
		time.Sleep(pollEvery)
	}
}

// rolloutTimeout is how long restoring trip-service may take.
const rolloutTimeout = 2 * time.Minute

// kubectlTimeout bounds each kubectl call so a hung one fails the test and
// lets cleanup restore trip-service; it must exceed rolloutTimeout.
const kubectlTimeout = rolloutTimeout + time.Minute

// kubectl runs kubectl against the e2e cluster and returns its trimmed
// output, failing the test on error.
func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), kubectlTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", append([]string{"--context", kubeContext()}, args...)...).CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("kubectl %s: timed out after %s: %s", strings.Join(args, " "), kubectlTimeout, out)
	}
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// cluster is the deployed ride loop: the public gateway for rider traffic and
// a NATS port-forward for internal state.
type cluster struct {
	js                jetstream.JetStream
	activeRides       jetstream.KeyValue
	driverAssignments jetstream.KeyValue
	driverPositions   jetstream.KeyValue
}

// connect port-forwards NATS and opens the KV buckets the tests assert on. It
// fails fast when trip-service is scaled to zero, which an aborted outage run
// leaves behind, instead of surfacing it as a port-forward error.
func connect(t *testing.T) cluster {
	t.Helper()
	if n := kubectl(t, "-n", "rideshare", "get", tripDeploy, "-o", "jsonpath={.spec.replicas}"); n == "" || n == "0" {
		t.Fatalf("%s has %q replicas, probably left scaled down by an aborted run; scale it back up first", tripDeploy, n)
	}
	var c cluster
	natsPort := portForward(t, "rideshare-infra", "nats", 4222)

	nc, err := nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", natsPort))
	if err != nil {
		t.Fatalf("connect nats: %v", err)
	}
	t.Cleanup(nc.Close)
	if c.js, err = jetstream.New(nc); err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if c.activeRides, err = c.js.KeyValue(ctx, natsx.ActiveRidesBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.ActiveRidesBucket, err)
	}
	if c.driverAssignments, err = c.js.KeyValue(ctx, natsx.DriverAssignmentsBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.DriverAssignmentsBucket, err)
	}
	if c.driverPositions, err = c.js.KeyValue(ctx, natsx.DriverPositionsBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.DriverPositionsBucket, err)
	}
	return c
}

// pickup and dropoff are where book sends every ride: central points, not
// on the shoreline, so an idle driver is more likely to be nearby, and close
// enough by road (about 2.6 km) that the trip leg finishes in a reasonable
// time for a local test run at the driver simulator's realistic speed cap.
var (
	pickup  = events.Place{Lat: 37.7599, Lng: -122.4148, Label: "Mission"}
	dropoff = events.Place{Lat: 37.7430, Lng: -122.4150, Label: "Bernal Heights"}
)

// idleDriverNearPickupTimeout bounds how long book waits for an idle driver
// near pickup before booking, so a quiet run with no nearby driver fails
// fast with its own message instead of looking like a slow or broken ride.
const idleDriverNearPickupTimeout = 90 * time.Second

// idleDriverRadiusMeters is how close an idle driver must be to pickup,
// straight line, before booking proceeds.
const idleDriverRadiusMeters = 2000.0

// pickupRoadFactor is the assumed worst-case ratio of road distance to
// straight-line distance for a driver gated by idleDriverRadiusMeters:
// close by straight line doesn't mean close by road when a freeway on-ramp
// sits between the driver and pickup. It is deliberately not
// sim.PickupRoadFactor, the typical ratio quotes use, so tuning the quote
// can never shrink this budget.
const pickupRoadFactor = 3.0

// legDuration bounds a leg of at most meters driven at speed, its paced
// speed as published by every moving position. A leg paced below
// sim.MaxSpeed meets its target exactly (or beats it at sim.MinSpeed), so
// only a leg at the cap can take longer. Multiplying by float64(time.Second)
// before converting keeps the result exact at nanosecond precision.
func legDuration(meters, speed float64, target time.Duration) time.Duration {
	if speed < sim.MaxSpeed {
		return target
	}
	return time.Duration(meters / speed * float64(time.Second))
}

// pickupLegBudget bounds a pickup leg paced at speed: the farthest by road a
// driver gated by idleDriverRadiusMeters can be. It is only as tight as
// pickupRoadFactor's assumption.
func pickupLegBudget(speed float64) time.Duration {
	return legDuration(idleDriverRadiusMeters*pickupRoadFactor, speed, sim.PickupTarget)
}

// tripRoadDistanceMeters is pickup to dropoff's road distance, queried
// directly from the osrm deployment the services themselves route through.
// It is only used to size tripLegBudget.
const tripRoadDistanceMeters = 2600.0

// tripLegBudget bounds the trip leg once underway at speed: the fixed
// route's road distance, plus margin for the fleet's own job-scheduling
// latency (route fetch, phase transitions) on top of the raw drive time.
func tripLegBudget(speed float64) time.Duration {
	return legDuration(tripRoadDistanceMeters, speed, sim.TripTarget) + 30*time.Second
}

// dispatchOverhead covers everything in a ride besides driving: quoting,
// booking, matching, dispatching and the arrive dwell.
const dispatchOverhead = 1 * time.Minute

// rideOverhead bounds a ride (book to Completed) before its legs' budgets
// are added: dispatch overhead and a margin for polling cadence and
// scheduling jitter.
const rideOverhead = dispatchOverhead + time.Minute

// leftoverRideBound bounds how long a ride left by an earlier run can take
// to finish. Its legs' speeds aren't observed, so each is assumed driven at
// sim.MaxSpeed, which every leg long enough to need the cap is.
var leftoverRideBound = rideOverhead + pickupLegBudget(sim.MaxSpeed) + tripLegBudget(sim.MaxSpeed)

// waitIdleDriverNearPickup waits for some idle driver_positions entry,
// unheld by any trip, within idleDriverRadiusMeters of pickup, so a slow
// pickup leg from a too-distant driver is never mistaken for a
// ride-completion failure.
func (c cluster) waitIdleDriverNearPickup(t *testing.T) {
	t.Helper()
	start := time.Now()
	var nearestFound float64
	eventually(t, fmt.Sprintf("idle driver within %.0fm of pickup", idleDriverRadiusMeters), idleDriverNearPickupTimeout, func() (bool, error) {
		ctx := context.Background()
		keys, err := c.driverPositions.Keys(ctx)
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return false, errors.New("no driver positions published yet")
		}
		if err != nil {
			return false, err
		}
		nearest := math.Inf(1)
		for _, k := range keys {
			e, err := c.driverPositions.Get(ctx, k)
			if err != nil {
				continue
			}
			var p sim.DriverPosition
			if err := json.Unmarshal(e.Value(), &p); err != nil || p.Status != sim.StatusIdle {
				continue
			}
			// A driver already held by a trip isn't idle from matching's
			// point of view, even while its own status still says idle.
			if absent, err := keyAbsent(ctx, c.driverAssignments, k, ""); err != nil || !absent {
				continue
			}
			nearest = math.Min(nearest, geo.HaversineMeters(events.Place{Lat: p.Lat, Lng: p.Lng}, pickup))
		}
		if nearest <= idleDriverRadiusMeters {
			nearestFound = nearest
			return true, nil
		}
		if math.IsInf(nearest, 1) {
			return false, errors.New("no idle, unheld driver found")
		}
		return false, fmt.Errorf("nearest idle driver is %.0f m from pickup", nearest)
	})
	t.Logf("nearest idle driver was %.0f m from pickup, found after %s", nearestFound, time.Since(start).Round(time.Second))
}

// book quotes and books a ride for r, once any earlier ride of theirs has
// finished, and returns the new trip's id, the id of the trace its requests
// carry and the quoted fare. opts apply to both the quote and the booking
// request.
func (c cluster) book(t *testing.T, r rider, opts ...func(*http.Request)) (tripID, traceID string, fareCents int64) {
	t.Helper()
	waitIdle(t, r, c.activeRides)
	c.waitIdleDriverNearPickup(t)

	// A fixed trace id lets the test find this ride's spans in Jaeger.
	traceID = strings.ReplaceAll(uuid.NewString(), "-", "")
	opts = append(opts, withHeader("traceparent", "00-"+traceID+"-"+traceID[:16]+"-01"))

	var q api.QuoteResponse
	doJSON(t, r, http.MethodPost, tripURL+"/quotes", api.QuoteRequest{
		Pickup:  pickup,
		Dropoff: dropoff,
	}, &q, opts...)
	if q.QuoteToken == "" || q.FareCents <= 0 {
		t.Fatalf("bad quote: %+v", q)
	}

	tripID = uuid.NewString()
	doJSON(t, r, http.MethodPost, tripURL+"/rides", api.BookRequest{TripID: tripID, QuoteToken: q.QuoteToken}, nil, opts...)
	t.Logf("booked trip %s for %s, fare %d cents, trace %s", tripID, r.username, q.FareCents, traceID)
	return tripID, traceID, q.FareCents
}

// legSpeed returns the speed of driverID's latest position on tripID, if it
// is in status and moving. Every moving position of a leg carries the leg's
// paced speed; a driver waiting for its route or dwelling reports 0.
func (c cluster) legSpeed(driverID, tripID, status string) (float64, bool) {
	e, err := c.driverPositions.Get(context.Background(), driverID)
	if err != nil {
		return 0, false
	}
	var p sim.DriverPosition
	if err := json.Unmarshal(e.Value(), &p); err != nil || p.TripID != tripID || p.Status != status || p.Speed <= 0 {
		return 0, false
	}
	return p.Speed, true
}

// waitLegSpeed waits for driverID to publish its paced speed for tripID's
// leg in status.
func (c cluster) waitLegSpeed(t *testing.T, driverID, tripID, status string) float64 {
	t.Helper()
	var speed float64
	eventually(t, fmt.Sprintf("driver %s %s speed", driverID, status), settleWindow, func() (bool, error) {
		var ok bool
		speed, ok = c.legSpeed(driverID, tripID, status)
		return ok, fmt.Errorf("no moving %s position for trip %s", status, tripID)
	})
	return speed
}

// follow polls r's trip until it is Completed, calling onState once per
// newly observed state with the trip as seen at that state, and returns the
// completed trip and every state seen. The deadline starts at rideOverhead
// and grows by each leg's budget once the driver publishes the leg's paced
// speed. Time spent in onState doesn't count, since onState bounds its own
// waits.
func (c cluster) follow(t *testing.T, r rider, tripID string, onState func(tripView)) (tripView, map[api.TripState]bool) {
	t.Helper()
	seen := map[api.TripState]bool{}
	budgeted := map[string]bool{}
	var lastErr error
	start := time.Now()
	deadline := start.Add(rideOverhead)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("trip %s not Completed within %s, states seen: %v, last poll error: %v", tripID, deadline.Sub(start).Round(time.Second), seen, lastErr)
		}
		tr, err := currentTrip(r)
		lastErr = err
		if err == nil && tr != nil && tr.ID == tripID && tr.DriverID != "" {
			for status, budget := range map[string]func(float64) time.Duration{sim.StatusEnroute: pickupLegBudget, sim.StatusOntrip: tripLegBudget} {
				if speed, ok := c.legSpeed(tr.DriverID, tripID, status); ok && !budgeted[status] {
					budgeted[status] = true
					deadline = deadline.Add(budget(speed))
					t.Logf("trip %s: %s leg paced at %.1f m/s, budget %s", tripID, status, speed, budget(speed).Round(time.Second))
				}
			}
		}
		if err == nil && tr != nil && tr.ID == tripID && !seen[tr.State] {
			t.Logf("trip %s: %s after %s", tripID, tr.State, time.Since(start).Round(time.Second))
			seen[tr.State] = true
			if onState != nil {
				began := time.Now()
				onState(*tr)
				deadline = deadline.Add(time.Since(began))
			}
			switch tr.State {
			case api.TripCompleted:
				return *tr, seen
			case api.TripCancelled, api.TripNoDriverFound:
				t.Fatalf("trip %s ended %s, states seen: %v", tripID, tr.State, seen)
			}
		}
		time.Sleep(pollEvery)
	}
}

// tripAfterOutage reads r's current trip, retrying only transport errors
// (a connection blip) for a short bounded time, never a wrong state.
func (c cluster) tripAfterOutage(t *testing.T, r rider) *tripView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tr, err := currentTrip(r)
		var netErr net.Error
		if err == nil || !errors.As(err, &netErr) || time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("read trip after outage: %v", err)
			}
			return tr
		}
		time.Sleep(pollEvery)
	}
}

// arrivalToleranceMeters is how far from the requested dropoff the driver's
// parked position may be: the simulator drives the OSRM route, which ends
// at the road snapped to the dropoff.
const arrivalToleranceMeters = 150.0

// waitDriverAtDropoff waits up to timeout for driverID's published position
// to be at the dropoff on tripID, proving the driver finished the trip
// while trip-service was down.
func (c cluster) waitDriverAtDropoff(t *testing.T, driverID, tripID string, timeout time.Duration) {
	t.Helper()
	eventually(t, "driver "+driverID+" at the dropoff", timeout, func() (bool, error) {
		e, err := c.driverPositions.Get(context.Background(), driverID)
		if err != nil {
			return false, err
		}
		var p sim.DriverPosition
		if err := json.Unmarshal(e.Value(), &p); err != nil {
			return false, err
		}
		if p.TripID != tripID || p.Status != sim.StatusOntrip {
			return false, fmt.Errorf("position is for trip %q, status %q", p.TripID, p.Status)
		}
		d := geo.HaversineMeters(events.Place{Lat: p.Lat, Lng: p.Lng}, dropoff)
		if d > arrivalToleranceMeters {
			return false, fmt.Errorf("%.0f m from the dropoff", d)
		}
		t.Logf("driver %s is %.0f m from the dropoff", driverID, d)
		return true, nil
	})
}

// settled checks that the completed trip's payment is captured and both of
// its KV reservations are released.
func (c cluster) settled(t *testing.T, r rider, final tripView) {
	t.Helper()
	if final.DriverID == "" {
		t.Fatalf("completed trip has no driverId: %+v", final)
	}
	ctx := context.Background()
	eventually(t, "paymentStatus captured", settleWindow, func() (bool, error) {
		tr, err := currentTrip(r)
		if err != nil {
			return false, err
		}
		if tr == nil || tr.ID != final.ID {
			return false, errors.New("trip not visible")
		}
		return tr.PaymentStatus == "captured", fmt.Errorf("paymentStatus %q", tr.PaymentStatus)
	})
	eventually(t, "active_rides/"+r.sub+" released", settleWindow, func() (bool, error) {
		return keyAbsent(ctx, c.activeRides, r.sub, "")
	})
	// The freed driver may already hold a new simulated trip, which counts as released.
	eventually(t, "driver_assignments/"+final.DriverID+" released", settleWindow, func() (bool, error) {
		return keyAbsent(ctx, c.driverAssignments, final.DriverID, final.ID)
	})
}

// TestRideEndToEnd books a ride and follows it to Completed, then checks
// payment capture and that both KV reservations are released.
func TestRideEndToEnd(t *testing.T) {
	r := demoRider(t, 1)
	c := connect(t)
	tripID, traceID, _ := c.book(t, r)

	final, seen := c.follow(t, r, tripID, nil)
	for _, s := range []api.TripState{api.TripDriverAssigned, api.TripDriverArrived, api.TripInProgress} {
		if !seen[s] {
			t.Errorf("never observed state %s, states seen: %v", s, seen)
		}
	}
	c.settled(t, r, final)
	assertTraceThroughMesh(t, traceID)
}

// podDeleteTimeout bounds how long the outage test waits for trip-service's
// pods to actually terminate after being scaled to 0.
const podDeleteTimeout = 1 * time.Minute

// outageArrival bounds how long the outage test waits for the driver to
// actually reach the dropoff with trip-service down, so the wait is tied to
// the driver arriving rather than to a sleep sized for one particular route
// and speed. It is the trip leg's budget at speed, plus a minute: the driver
// is still driving the same fixed trip leg, just with trip-service down for
// part of it.
func outageArrival(speed float64) time.Duration { return tripLegBudget(speed) + time.Minute }

// outageHold is extra time held past the driver's arrival at the dropoff,
// so trip-service is restored only once a few more re-sent completes have
// had a chance to hit the downed service.
const outageHold = 10 * time.Second

// TestRideSurvivesTripServiceOutage takes trip-service down while a trip is
// InProgress and holds it down until the driver reaches the dropoff, so the
// driver simulator keeps re-sending complete against a downed service, and
// the trip still completes and is paid once trip-service is back.
func TestRideSurvivesTripServiceOutage(t *testing.T) {
	r := demoRider(t, 1)
	c := connect(t)
	replicas := kubectl(t, "-n", "rideshare", "get", tripDeploy, "-o", "jsonpath={.spec.replicas}")
	restore := func() {
		kubectl(t, "-n", "rideshare", "scale", tripDeploy, "--replicas="+replicas)
		kubectl(t, "-n", "rideshare", "rollout", "status", tripDeploy, "--timeout="+rolloutTimeout.String())
	}
	t.Cleanup(func() {
		if kubectl(t, "-n", "rideshare", "get", tripDeploy, "-o", "jsonpath={.spec.replicas}") != replicas {
			restore()
		}
	})

	tripID, _, _ := c.book(t, r)
	outageRan := false
	final, _ := c.follow(t, r, tripID, func(tr tripView) {
		if tr.State != api.TripInProgress {
			return
		}
		if tr.DriverID == "" {
			t.Fatalf("trip %s has no assigned driver at InProgress (trip %+v)", tripID, tr)
		}
		arrival := outageArrival(c.waitLegSpeed(t, tr.DriverID, tripID, sim.StatusOntrip))
		t.Log("scaling trip-service to 0")
		kubectl(t, "-n", "rideshare", "scale", tripDeploy, "--replicas=0")
		kubectl(t, "-n", "rideshare", "wait", "--for=delete", "pod", "-l", "app=trip-service", "--timeout="+podDeleteTimeout.String())
		t.Logf("trip-service pods gone, waiting up to %s for the driver to reach the dropoff", arrival.Round(time.Second))
		c.waitDriverAtDropoff(t, tr.DriverID, tripID, arrival)
		t.Logf("driver arrived, holding the outage %s more", outageHold)
		time.Sleep(outageHold)
		// The driver is parked at the dropoff still on this trip, so the
		// trip must still be InProgress: Completed here would mean
		// trip-service accepted a complete while it was supposed to be
		// down.
		after := c.tripAfterOutage(t, r)
		if after == nil || after.ID != tripID || after.State != api.TripInProgress {
			t.Fatalf("trip %s not InProgress at the end of the outage (trip %+v): the outage did not span the trip's completion", tripID, after)
		}
		outageRan = true
		t.Logf("restoring trip-service to %s replicas", replicas)
		restore()
	})
	if !outageRan {
		t.Fatalf("trip %s was never observed InProgress, so trip-service was not taken down mid-trip", tripID)
	}
	c.settled(t, r, final)
}

// jaegerURL is the Jaeger v2 query API exposed on the host.
const jaegerURL = "http://localhost:8082"

// traceTimeout bounds how long spans may lag behind the request that
// produced them.
const traceTimeout = 30 * time.Second

type otlpAttr struct {
	Key   string `json:"key"`
	Value struct {
		StringValue string `json:"stringValue"`
	} `json:"value"`
}

type otlpTrace struct {
	Result struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []otlpAttr `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []struct {
					Name       string     `json:"name"`
					Attributes []otlpAttr `json:"attributes"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	} `json:"result"`
}

func attr(attrs []otlpAttr, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Value.StringValue
		}
	}
	return ""
}

// matchingSpan prefixes the name of the waypoint's span for a call to
// matching. Only dispatch calls matching, and dispatch learns of a ride from the
// RideRequested event, so that span in the ride's trace proves the traceparent
// survived the NATS hop.
const matchingSpan = "matching.rideshare.svc.cluster.local:"

// assertTraceThroughMesh waits for traceID to hold a span from the ingress
// gateway, one from the namespace waypoint, and the waypoint's span for
// matching: one trace per ride across the mesh and the async event hop. The
// gateway reports service.name "ingress.rideshare". Waypoint spans are
// identified by the span attribute istio.canonical_service=waypoint and named
// after the destination service; their service.name differs between Istio
// versions.
func assertTraceThroughMesh(t *testing.T, traceID string) {
	t.Helper()
	var services []string
	eventually(t, "trace "+traceID+" with ingress, waypoint and matching spans", traceTimeout, func() (bool, error) {
		status, body, err := send(nil, http.MethodGet, jaegerURL+"/api/v3/traces/"+traceID, nil)
		if err != nil {
			return false, err
		}
		if status != http.StatusOK {
			return false, fmt.Errorf("jaeger status %d: %.200s", status, body)
		}
		var tr otlpTrace
		if err := json.Unmarshal(body, &tr); err != nil {
			return false, fmt.Errorf("decode trace: %w", err)
		}
		var ingress, waypoint, matching bool
		services = services[:0]
		for _, rs := range tr.Result.ResourceSpans {
			name := attr(rs.Resource.Attributes, "service.name")
			services = append(services, name)
			ingress = ingress || name == "ingress.rideshare"
			for _, ss := range rs.ScopeSpans {
				for _, sp := range ss.Spans {
					fromWaypoint := attr(sp.Attributes, "istio.canonical_service") == "waypoint"
					waypoint = waypoint || fromWaypoint
					matching = matching || fromWaypoint && strings.HasPrefix(sp.Name, matchingSpan)
				}
			}
		}
		return ingress && waypoint && matching, fmt.Errorf("ingress=%t waypoint=%t matching=%t, service names found: %v", ingress, waypoint, matching, services)
	})
	t.Logf("trace %s spans services %v", traceID, services)
}

// TestForgedRiderHeaderIsOverwritten books as demo-rider-2 (standard tier)
// while sending x-rider-id for demo-rider-1 and x-rider-tier beta. The
// gateway must overwrite both from the token, so the trip belongs to
// demo-rider-2 and demo-rider-1 never sees it. Only the rider id is observable
// through the public API: quotes price identically for beta and standard.
func TestForgedRiderHeaderIsOverwritten(t *testing.T) {
	attacker, victim := demoRider(t, 2), demoRider(t, 1)
	c := connect(t)
	// The victim must hold no ride of their own, or the absent-key check below is meaningless.
	waitIdle(t, victim, c.activeRides)

	tripID, _, _ := c.book(t, attacker, withHeader("x-rider-id", victim.sub), withHeader("x-rider-tier", "beta"))
	// Cancel through the public API so the next test finds the rider idle.
	t.Cleanup(func() {
		if err := request(&attacker, http.MethodPost, tripURL+"/rides/"+tripID+"/cancel", nil, nil); err != nil {
			t.Errorf("cancel trip %s: %v", tripID, err)
		}
		waitIdle(t, attacker, c.activeRides)
	})

	eventually(t, "trip visible to the token's owner", settleWindow, func() (bool, error) {
		tr, err := currentTrip(attacker)
		if err != nil {
			return false, err
		}
		return tr != nil && tr.ID == tripID, fmt.Errorf("current trip %+v", tr)
	})
	// The victim may have an older finished trip; only the new one matters.
	if tr, err := currentTrip(victim); err != nil || (tr != nil && tr.ID == tripID) {
		t.Fatalf("forged x-rider-id leaked the trip to the victim: trip %+v, err %v", tr, err)
	}
	ctx := context.Background()
	if absent, _ := keyAbsent(ctx, c.activeRides, attacker.sub, ""); absent {
		t.Errorf("active_rides/%s not held by the token's owner", attacker.sub)
	}
	if absent, _ := keyAbsent(ctx, c.activeRides, victim.sub, ""); !absent {
		t.Errorf("active_rides/%s held: the forged x-rider-id won", victim.sub)
	}
}

// TestOpsRouteRequiresOpsRole asserts /api/query/ops/* needs a token with the
// ops realm role.
func TestOpsRouteRequiresOpsRole(t *testing.T) {
	const url = queryURL + "/ops/snapshot"
	ops := login(t, "ops", fixturePassword)
	rider1 := demoRider(t, 1)

	for _, tc := range []struct {
		name string
		who  *rider
		want int
	}{
		{"no token", nil, http.StatusUnauthorized},
		{"rider token", &rider1, http.StatusForbidden},
		{"ops token", &ops, http.StatusOK},
	} {
		status, body, err := send(tc.who, http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if status != tc.want {
			t.Errorf("%s: status %d, want %d (body %.200s)", tc.name, status, tc.want, body)
		}
	}
}

// TestAdminServiceAccountTokenRejected asserts a valid realm token without
// the rider audience (hail-admin's service account) is rejected.
func TestAdminServiceAccountTokenRejected(t *testing.T) {
	enc := kubectl(t, "-n", "rideshare-infra", "get", "secret", "keycloak-credentials",
		"-o", "jsonpath={.data.HAIL_ADMIN_CLIENT_SECRET}")
	secret, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatalf("decode hail-admin client secret: %v", err)
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {"hail-admin"},
		"client_secret": {string(secret)},
	}
	resp, err := httpClient.PostForm(gatewayURL+"/auth/realms/"+keycloakRealm+"/protocol/openid-connect/token", form)
	if err != nil {
		t.Fatalf("client_credentials grant for hail-admin: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil || body.AccessToken == "" {
		t.Fatalf("client_credentials grant for hail-admin: status %d, no access_token", resp.StatusCode)
	}
	if aud := decodeClaims(t, body.AccessToken).audiences(); slices.Contains(aud, "hail-api") {
		t.Fatalf("hail-admin token unexpectedly has aud %v", aud)
	}

	admin := rider{username: "hail-admin", token: body.AccessToken}
	status, respBody, err := send(&admin, http.MethodGet, queryURL+"/me/trip", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Envoy's jwt_authn answers an audience mismatch with 403, not 401.
	if status != http.StatusForbidden || !strings.Contains(string(respBody), "Audiences") {
		t.Errorf("admin service-account token: status %d, want 403 audience rejection (body %.200s)", status, respBody)
	}
}

// TestTierlessTokenRejected asserts a valid, correctly scoped token with no
// tier claim is rejected, so a forged x-rider-tier can never reach a backend
// (claimsToHeaders skips absent claims).
func TestTierlessTokenRejected(t *testing.T) {
	r := login(t, "test-no-tier", fixturePassword)
	if tier := decodeClaims(t, r.token).Tier; tier != "" {
		t.Fatalf("test-no-tier token has tier %q, want none", tier)
	}
	status, body, err := send(&r, http.MethodGet, queryURL+"/me/trip", nil, withHeader("x-rider-tier", "beta"))
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden {
		t.Errorf("GET /me/trip with tierless token: status %d, want 403 (body %.200s)", status, body)
	}
}
