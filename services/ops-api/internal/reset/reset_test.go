package reset_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/reset"
)

// recorder is every fake's shared log, in call order.
type recorder struct {
	mu    sync.Mutex
	calls []string
	// fail makes the call with this name fail.
	fail string
	// block, when set, holds WaitAvailable until it is closed.
	block chan struct{}
	// hang makes the call with this name wait for its context to end.
	hang string
	// replicas are the Deployments' spec.replicas, 1 when unlisted.
	replicas map[string]int
	// failReplicas makes reading this Deployment's replicas fail.
	failReplicas string
}

// recordCtx records call like a real API call: it fails on a done
// context, and the hang call waits for that first.
func (r *recorder) recordCtx(ctx context.Context, call string) error {
	if call == r.hang {
		<-ctx.Done()
	}
	if err := r.record(call); err != nil {
		return err
	}
	return ctx.Err()
}

func (r *recorder) record(call string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
	if call == r.fail {
		return errors.New(call + " failed")
	}
	return nil
}

func (r *recorder) log() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

type fakeEngine struct{ r *recorder }

// Exclusive fails without a deadline: the wait for the engine must count
// against the reset's budget.
func (e fakeEngine) Exclusive(ctx context.Context, fn func(engine.Reverter) error) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("Exclusive without a deadline")
	}
	if err := e.r.record("lock"); err != nil {
		return err
	}
	defer func() { _ = e.r.record("unlock") }()
	return fn(e)
}

func (e fakeEngine) RevertAll(context.Context) error { return e.r.record("revert-all") }

type fakeStreams struct{ r *recorder }

func (s fakeStreams) Purge(ctx context.Context, stream string) error {
	return s.r.recordCtx(ctx, "purge "+stream)
}

type fakeDeployments struct{ r *recorder }

// Replicas reads without recording: only changes are logged.
func (d fakeDeployments) Replicas(_ context.Context, name string) (int, error) {
	d.r.mu.Lock()
	defer d.r.mu.Unlock()
	if name == d.r.failReplicas {
		return 0, errors.New("read " + name + " failed")
	}
	if n, ok := d.r.replicas[name]; ok {
		return n, nil
	}
	return 1, nil
}

func (d fakeDeployments) Scale(ctx context.Context, name string, replicas int) error {
	return d.r.recordCtx(ctx, fmt.Sprintf("scale %s %d", name, replicas))
}

func (d fakeDeployments) Restart(_ context.Context, name string) error {
	return d.r.record("restart " + name)
}

func (d fakeDeployments) WaitAvailable(ctx context.Context, names ...string) error {
	if d.r.block != nil {
		select {
		case <-d.r.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.r.record("wait " + strings.Join(names, ","))
}

type fakeCounters struct{ r *recorder }

func (c fakeCounters) Reset() { _ = c.r.record("clear-counters") }

type fakeHistory struct{ r *recorder }

func (h fakeHistory) DeleteGuestRides(context.Context) error {
	return h.r.record("history guest-rides")
}

type fakeJoin struct{ r *recorder }

func (j fakeJoin) RotateCode(context.Context) error { return j.r.record("join rotate") }

func (j fakeJoin) DeleteGuests(context.Context) (int, error) {
	return 3, j.r.record("join delete-guests")
}

func newResetter(r *recorder, eng reset.Engine) *reset.Resetter {
	if eng == nil {
		eng = fakeEngine{r}
	}
	return &reset.Resetter{
		Engine:      eng,
		Streams:     fakeStreams{r},
		Deployments: fakeDeployments{r},
		Counters:    fakeCounters{r},
		History:     fakeHistory{r},
		Join:        fakeJoin{r},
	}
}

var resetCalls = []string{
	"revert-all",
	"scale driver-simulator 0",
	"scale rider-simulator 0",
	"purge RIDES",
	"purge OPS",
	"purge KV_driver_positions",
	"purge KV_driver_assignments",
	"purge KV_active_rides",
	"clear-counters",
	"history guest-rides",
	"restart query-service",
	"restart dispatch",
	"scale driver-simulator 1",
	"scale rider-simulator 1",
	"wait query-service,dispatch,driver-simulator,rider-simulator",
}

var resetSteps = []string{
	"revert-scenarios", "stop-simulators", "purge-streams", "clear-counters",
	"delete-guest-rides", "restart-services", "start-simulators", "wait-available",
}

func stepNames(res reset.Result) []string {
	var out []string
	for _, s := range res.Steps {
		out = append(out, s.Name)
	}
	return out
}

func failedSteps(res reset.Result) []string {
	var out []string
	for _, s := range res.Steps {
		if s.Failed {
			out = append(out, s.Name)
		}
	}
	return out
}

func TestResetSequenceOrder(t *testing.T) {
	r := &recorder{}
	res, err := newResetter(r, nil).Reset(context.Background())
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	want := slices.Concat([]string{"lock"}, resetCalls, []string{"unlock"})
	if got := r.log(); !slices.Equal(got, want) {
		t.Fatalf("calls:\n got %v\nwant %v", got, want)
	}
	for _, c := range r.log() {
		if strings.Contains(c, "join") {
			t.Fatalf("reset touched %q: the join bucket and guests are kept", c)
		}
	}
	if got := stepNames(res); !slices.Equal(got, resetSteps) {
		t.Fatalf("steps = %v, want %v", got, resetSteps)
	}
}

func TestResetFailureRestartsSimulators(t *testing.T) {
	r := &recorder{fail: "purge OPS"}
	res, err := newResetter(r, nil).Reset(context.Background())
	var stepErr *reset.StepError
	if !errors.As(err, &stepErr) || stepErr.Step != "purge-streams" {
		t.Fatalf("Reset error = %v, want the purge-streams step named", err)
	}
	got := r.log()
	want := []string{"purge OPS", "scale driver-simulator 1", "scale rider-simulator 1", "unlock"}
	if !slices.Equal(got[len(got)-len(want):], want) {
		t.Fatalf("calls end %v, want %v", got, want)
	}
	if slices.Contains(got, "clear-counters") {
		t.Fatal("reset went on past the failed step")
	}
	if names := stepNames(res); !slices.Equal(names, []string{"revert-scenarios", "stop-simulators", "purge-streams", "start-simulators"}) {
		t.Fatalf("steps = %v", names)
	}
	if failed := failedSteps(res); !slices.Equal(failed, []string{"purge-streams"}) {
		t.Fatalf("failed steps = %v, want only purge-streams: the recovery worked", failed)
	}
}

// TestResetNamesTheFailedStepWhenRecoveryFailsToo fails a step and then
// the recovery start: the error still names the step that failed first.
func TestResetNamesTheFailedStepWhenRecoveryFailsToo(t *testing.T) {
	r := &recorder{hang: "purge OPS", fail: "scale driver-simulator 1"}
	rs := newResetter(r, nil)
	rs.Timeout = 50 * time.Millisecond
	res, err := rs.Reset(context.Background())
	var stepErr *reset.StepError
	if !errors.As(err, &stepErr) || stepErr.Step != "purge-streams" {
		t.Fatalf("Reset error = %v, want the purge-streams step named", err)
	}
	if !strings.Contains(err.Error(), "start-simulators") {
		t.Fatalf("Reset error = %v, want the failed recovery reported", err)
	}
	if failed := failedSteps(res); !slices.Equal(failed, []string{"purge-streams", "start-simulators"}) {
		t.Fatalf("failed steps = %v, want the failed step and its recovery", failed)
	}
}

// TestResetTimeoutStillRestartsSimulators runs the reset out of time while
// the simulators are stopped: starting them again must not share the
// expired budget.
func TestResetTimeoutStillRestartsSimulators(t *testing.T) {
	r := &recorder{hang: "purge OPS"}
	rs := newResetter(r, nil)
	rs.Timeout = 50 * time.Millisecond
	_, err := rs.Reset(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Reset error = %v, want the deadline", err)
	}
	got := r.log()
	want := []string{"purge OPS", "scale driver-simulator 1", "scale rider-simulator 1", "unlock"}
	if !slices.Equal(got[len(got)-len(want):], want) {
		t.Fatalf("calls end %v, want %v", got, want)
	}
	if errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "start-simulators") {
		t.Fatalf("recovery start failed: %v", err)
	}
}

// TestResetRestoresSimulatorReplicas starts each simulator with the
// replicas it had, and one where an unfinished reset left none.
func TestResetRestoresSimulatorReplicas(t *testing.T) {
	r := &recorder{replicas: map[string]int{"driver-simulator": 2, "rider-simulator": 0}}
	if _, err := newResetter(r, nil).Reset(context.Background()); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	got := r.log()
	for _, want := range []string{"scale driver-simulator 2", "scale rider-simulator 1"} {
		if !slices.Contains(got, want) {
			t.Fatalf("calls %v lack %q", got, want)
		}
	}
}

// TestResetReadFailureStopsNoSimulator fails reading the replicas: nothing
// was stopped, so nothing is scaled at all.
func TestResetReadFailureStopsNoSimulator(t *testing.T) {
	r := &recorder{failReplicas: "rider-simulator"}
	if _, err := newResetter(r, nil).Reset(context.Background()); err == nil || !strings.Contains(err.Error(), "stop-simulators") {
		t.Fatalf("Reset error = %v, want the stop-simulators step named", err)
	}
	for _, c := range r.log() {
		if strings.HasPrefix(c, "scale ") {
			t.Fatalf("calls %v scale a simulator", r.log())
		}
	}
}

func TestResetFailureBeforeStoppingLeavesSimulators(t *testing.T) {
	r := &recorder{fail: "revert-all"}
	if _, err := newResetter(r, nil).Reset(context.Background()); err == nil {
		t.Fatal("Reset: want the revert failure")
	}
	if got := r.log(); !slices.Equal(got, []string{"lock", "revert-all", "unlock"}) {
		t.Fatalf("calls = %v", got)
	}
}

func TestEndSessionRotatesBeforeDeletingGuests(t *testing.T) {
	r := &recorder{}
	res, err := newResetter(r, nil).EndSession(context.Background())
	if err != nil {
		t.Fatalf("EndSession: %v", err)
	}
	want := slices.Concat([]string{"lock", "join rotate", "join delete-guests"}, resetCalls, []string{"unlock"})
	if got := r.log(); !slices.Equal(got, want) {
		t.Fatalf("calls:\n got %v\nwant %v", got, want)
	}
	if res.GuestsDeleted != 3 || !slices.Equal(stepNames(res.Reset), resetSteps) {
		t.Fatalf("result = %+v", res)
	}
}

func TestEndSessionStopsWhenRotateFails(t *testing.T) {
	r := &recorder{fail: "join rotate"}
	if _, err := newResetter(r, nil).EndSession(context.Background()); err == nil {
		t.Fatal("EndSession: want the rotate failure")
	}
	if got := r.log(); !slices.Equal(got, []string{"lock", "join rotate", "unlock"}) {
		t.Fatalf("calls = %v: guests must not be deleted while the old code still admits", got)
	}
}

func TestResetIgnoresCallerCancellation(t *testing.T) {
	r := &recorder{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newResetter(r, nil).Reset(ctx); err != nil {
		t.Fatalf("Reset with a cancelled caller: %v", err)
	}
}

var fixture = fstest.MapFS{
	"canary/scenario.yaml": {Data: []byte(`title: Canary
summary: Canary rollout
evidence: quotes
steps:
  - label: "50%"
    apply: [route.yaml]
`)},
	"canary/route.yaml": {Data: []byte(`apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: scn-canary-route
  labels:
    hail.demo/scenario: canary
`)},
}

func realEngine(t *testing.T, fake *kubetest.Fake) *engine.Engine {
	t.Helper()
	list, err := scenarios.Load(fixture)
	if err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(fake, list, scenarios.Vars{AppNamespace: "app"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func step(t *testing.T, e *engine.Engine) int {
	t.Helper()
	views, err := e.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return views[0].CurrentStep
}

// TestResetSerializesWithSteps checks both orders: a step requested during
// a reset waits for it and then applies, and a reset requested during a
// step waits for it and then reverts it.
func TestResetSerializesWithSteps(t *testing.T) {
	ctx := context.Background()

	t.Run("step during reset is busy", func(t *testing.T) {
		fake := kubetest.NewFake()
		eng := realEngine(t, fake)
		r := &recorder{block: make(chan struct{})}
		rs := newResetter(r, eng)

		resetDone := make(chan error, 1)
		go func() {
			_, err := rs.Reset(ctx)
			resetDone <- err
		}()
		waitFor(t, func() bool { return slices.Contains(r.log(), "restart dispatch") })
		if _, err := eng.Next(ctx, "canary"); !errors.Is(err, engine.ErrBusy) {
			t.Fatalf("Next during the reset: got %v, want ErrBusy", err)
		}
		close(r.block)
		if err := <-resetDone; err != nil {
			t.Fatalf("Reset: %v", err)
		}
		if _, err := eng.Next(ctx, "canary"); err != nil {
			t.Fatalf("Next after the reset: %v", err)
		}
		if got := step(t, eng); got != 1 {
			t.Fatalf("step after reset then next = %d, want 1", got)
		}
	})

	t.Run("reset during step", func(t *testing.T) {
		fake := kubetest.NewFake()
		fake.ApplyDelay = 100 * time.Millisecond
		applying := make(chan struct{})
		var once sync.Once
		fake.OnApply = func() { once.Do(func() { close(applying) }) }
		eng := realEngine(t, fake)
		rs := newResetter(&recorder{}, eng)

		nextDone := make(chan error, 1)
		go func() {
			_, err := eng.Next(ctx, "canary")
			nextDone <- err
		}()
		// Next holds the engine while it applies; the reset waits for it.
		<-applying
		if _, err := rs.Reset(ctx); err != nil {
			t.Fatalf("Reset: %v", err)
		}
		if err := <-nextDone; err != nil {
			t.Fatalf("Next: %v", err)
		}
		if got := step(t, eng); got != 0 {
			t.Fatalf("step after next then reset = %d, want 0", got)
		}
		if left := fake.All("hail.demo/scenario"); len(left) != 0 {
			t.Fatalf("%d labeled objects left after reset", len(left))
		}
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
