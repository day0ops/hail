//go:build e2e

// Package e2e drives the deployed ride loop through kubectl port-forwards
// into the kind cluster created by `make up`.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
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
	tripDeploy   = "deploy/trip-service"
	rideDeadline = 3 * time.Minute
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
	l.Close()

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
			c.Close()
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
}

type riderView struct {
	Trip *tripView `json:"trip"`
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

// request sends a request as rider and decodes a 2xx JSON response into out
// (when non-nil).
func request(rider, method, url string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("x-rider-id", rider)
	req.Header.Set("x-rider-tier", "standard")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: status %d: %s", method, url, resp.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode %q: %w", method, url, data, err)
		}
	}
	return nil
}

// doJSON is request that fails the test on any error.
func doJSON(t *testing.T, rider, method, url string, body, out any) {
	t.Helper()
	if err := request(rider, method, url, body, out); err != nil {
		t.Fatal(err)
	}
}

func currentTrip(rider, queryURL string) (*tripView, error) {
	var v riderView
	if err := request(rider, http.MethodGet, queryURL+"/me/trip", nil, &v); err != nil {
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
func waitIdle(t *testing.T, rider, queryURL string, activeRides jetstream.KeyValue) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(rideDeadline)
	for time.Now().Before(deadline) {
		tr, err := currentTrip(rider, queryURL)
		if err == nil && (tr == nil || tr.State.Terminal()) {
			if ok, _ := keyAbsent(ctx, activeRides, rider, ""); ok {
				return
			}
		}
		if tr != nil && !tr.State.Terminal() {
			t.Logf("rider %s has active trip %s (%s) from an earlier run, waiting", rider, tr.ID, tr.State)
		}
		time.Sleep(5 * time.Second)
	}
	t.Fatalf("rider %s still has an active ride after %s; cancel it or wait for it to expire (active_rides TTL 10m)", rider, rideDeadline)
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

// cluster is the deployed ride loop reached through port-forwards.
type cluster struct {
	tripURL           string
	queryURL          string
	activeRides       jetstream.KeyValue
	driverAssignments jetstream.KeyValue
	driverPositions   jetstream.KeyValue
}

// connect port-forwards trip-service, query-service and NATS and opens the
// KV buckets the tests assert on. It fails fast when trip-service is scaled
// to zero, which an aborted outage run leaves behind, instead of surfacing
// it as a port-forward error.
func connect(t *testing.T) cluster {
	t.Helper()
	if n := kubectl(t, "-n", "rideshare", "get", tripDeploy, "-o", "jsonpath={.spec.replicas}"); n == "" || n == "0" {
		t.Fatalf("%s has %q replicas, probably left scaled down by an aborted run; scale it back up first", tripDeploy, n)
	}
	c := cluster{
		tripURL:  fmt.Sprintf("http://127.0.0.1:%d", portForward(t, "rideshare", "trip-service", 80)),
		queryURL: fmt.Sprintf("http://127.0.0.1:%d", portForward(t, "rideshare", "query-service", 80)),
	}
	natsPort := portForward(t, "rideshare-infra", "nats", 4222)

	nc, err := nats.Connect(fmt.Sprintf("nats://127.0.0.1:%d", natsPort))
	if err != nil {
		t.Fatalf("connect nats: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if c.activeRides, err = js.KeyValue(ctx, natsx.ActiveRidesBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.ActiveRidesBucket, err)
	}
	if c.driverAssignments, err = js.KeyValue(ctx, natsx.DriverAssignmentsBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.DriverAssignmentsBucket, err)
	}
	if c.driverPositions, err = js.KeyValue(ctx, natsx.DriverPositionsBucket); err != nil {
		t.Fatalf("open %s: %v", natsx.DriverPositionsBucket, err)
	}
	return c
}

// pickup and dropoff are where book sends every ride.
var (
	pickup  = events.Place{Lat: 37.7955, Lng: -122.3937, Label: "Ferry Building"}
	dropoff = events.Place{Lat: 37.7694, Lng: -122.4862, Label: "Golden Gate Park"}
)

// book quotes and books a ride for rider, once any earlier ride of theirs
// has finished, and returns the new trip's id.
func (c cluster) book(t *testing.T, rider string) string {
	t.Helper()
	waitIdle(t, rider, c.queryURL, c.activeRides)

	var q api.QuoteResponse
	doJSON(t, rider, http.MethodPost, c.tripURL+"/quotes", api.QuoteRequest{
		Pickup:  pickup,
		Dropoff: dropoff,
	}, &q)
	if q.QuoteToken == "" || q.FareCents <= 0 {
		t.Fatalf("bad quote: %+v", q)
	}

	tripID := uuid.NewString()
	doJSON(t, rider, http.MethodPost, c.tripURL+"/rides", api.BookRequest{TripID: tripID, QuoteToken: q.QuoteToken}, nil)
	t.Logf("booked trip %s for %s, fare %d cents", tripID, rider, q.FareCents)
	return tripID
}

// follow polls rider's trip until it is Completed, calling onState once per
// newly observed state, and returns the completed trip and every state seen.
func (c cluster) follow(t *testing.T, rider, tripID string, within time.Duration, onState func(api.TripState)) (tripView, map[api.TripState]bool) {
	t.Helper()
	seen := map[api.TripState]bool{}
	var lastErr error
	deadline := time.Now().Add(within)
	for {
		if time.Now().After(deadline) {
			t.Fatalf("trip %s not Completed within %s, states seen: %v, last poll error: %v", tripID, within, seen, lastErr)
		}
		tr, err := currentTrip(rider, c.queryURL)
		lastErr = err
		if err == nil && tr != nil && tr.ID == tripID && !seen[tr.State] {
			t.Logf("trip %s: %s", tripID, tr.State)
			seen[tr.State] = true
			if onState != nil {
				onState(tr.State)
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

// tripAfterOutage reads rider's current trip, retrying only transport
// errors (a port-forward blip) for a short bounded time, never a wrong state.
func (c cluster) tripAfterOutage(t *testing.T, rider string) *tripView {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		tr, err := currentTrip(rider, c.queryURL)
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

// waitDriverAtDropoff waits for driverID's published position to be at the
// dropoff on tripID, proving the driver finished the trip while trip-service
// was down.
func (c cluster) waitDriverAtDropoff(t *testing.T, driverID, tripID string) {
	t.Helper()
	eventually(t, "driver "+driverID+" at the dropoff", 20*time.Second, func() (bool, error) {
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
func (c cluster) settled(t *testing.T, rider string, final tripView) {
	t.Helper()
	if final.DriverID == "" {
		t.Fatalf("completed trip has no driverId: %+v", final)
	}
	ctx := context.Background()
	eventually(t, "paymentStatus captured", settleWindow, func() (bool, error) {
		tr, err := currentTrip(rider, c.queryURL)
		if err != nil {
			return false, err
		}
		if tr == nil || tr.ID != final.ID {
			return false, errors.New("trip not visible")
		}
		return tr.PaymentStatus == "captured", fmt.Errorf("paymentStatus %q", tr.PaymentStatus)
	})
	eventually(t, "active_rides/"+rider+" released", settleWindow, func() (bool, error) {
		return keyAbsent(ctx, c.activeRides, rider, "")
	})
	// The freed driver may already hold a new simulated trip, which counts as released.
	eventually(t, "driver_assignments/"+final.DriverID+" released", settleWindow, func() (bool, error) {
		return keyAbsent(ctx, c.driverAssignments, final.DriverID, final.ID)
	})
}

// TestRideEndToEnd books a ride and follows it to Completed, then checks
// payment capture and that both KV reservations are released.
func TestRideEndToEnd(t *testing.T) {
	const rider = "e2e-rider"
	c := connect(t)
	tripID := c.book(t, rider)

	final, seen := c.follow(t, rider, tripID, rideDeadline, nil)
	for _, s := range []api.TripState{api.TripDriverAssigned, api.TripDriverArrived, api.TripInProgress} {
		if !seen[s] {
			t.Errorf("never observed state %s, states seen: %v", s, seen)
		}
	}
	c.settled(t, rider, final)
}

// TestRideSurvivesTripServiceOutage takes trip-service down while a trip is
// InProgress, for longer than the trip leg takes, so the driver reaches the
// dropoff mid-outage: the driver simulator keeps re-sending complete, and
// the trip still completes and is paid once trip-service is back.
func TestRideSurvivesTripServiceOutage(t *testing.T) {
	const (
		rider  = "e2e-outage-rider"
		outage = 75 * time.Second
	)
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

	tripID := c.book(t, rider)
	outageRan := false
	final, _ := c.follow(t, rider, tripID, rideDeadline+outage, func(s api.TripState) {
		if s != api.TripInProgress {
			return
		}
		t.Logf("scaling trip-service to 0 for %s", outage)
		kubectl(t, "-n", "rideshare", "scale", tripDeploy, "--replicas=0")
		kubectl(t, "-n", "rideshare", "wait", "--for=delete", "pod", "-l", "app=trip-service", "--timeout=1m")
		t.Logf("trip-service pods gone, holding the outage for %s", outage)
		time.Sleep(outage)
		t.Log("checking the trip and driver during the outage")
		// query-service doesn't depend on trip-service, so it still shows
		// the trip: it must not have completed during the outage, and its
		// driver must be parked at the dropoff re-sending complete.
		tr := c.tripAfterOutage(t, rider)
		if tr == nil || tr.ID != tripID || tr.State != api.TripInProgress {
			t.Fatalf("trip %s not InProgress at the end of the outage (trip %+v): the outage did not span the trip's completion", tripID, tr)
		}
		c.waitDriverAtDropoff(t, tr.DriverID, tripID)
		outageRan = true
		t.Logf("restoring trip-service to %s replicas", replicas)
		restore()
	})
	if !outageRan {
		t.Fatalf("trip %s was never observed InProgress, so trip-service was not taken down mid-trip", tripID)
	}
	c.settled(t, rider, final)
}
