// Package reset returns the demo to a known state between runs (spec 10):
// reset clears every trip, scenario and guest ride but keeps guests and
// every other ride, and end session also removes the guests and rotates
// the join code. Both hold the scenario engine's lock, so no step
// interleaves with them.
package reset

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
)

// DefaultTimeout bounds one reset or end session, lock wait included. It
// ignores the caller's cancellation, so a closed tab cannot stop a reset
// halfway, and stays under the gateway's 90 s route timeout.
const DefaultTimeout = 75 * time.Second

// recoveryTimeout bounds starting the simulators again after a failure. It
// has its own budget because the failure may be the reset's own timeout
// running out.
const recoveryTimeout = 10 * time.Second

// Deployments ops-api restarts or scales. The chart's ops-api Role grants
// exactly these.
const (
	QueryService    = "query-service"
	Dispatch        = "dispatch"
	DriverSimulator = "driver-simulator"
	RiderSimulator  = "rider-simulator"
)

var (
	// Restarted hold trip state in memory, rebuilt from the purged streams.
	restarted = []string{QueryService, Dispatch}
	// The simulators are stopped while state is purged, so nothing writes
	// stale trips or positions in between, and re-seed the fleet on start.
	simulators = []string{DriverSimulator, RiderSimulator}
	// purged are the JetStream streams reset empties: the trip and ops
	// streams and the KV buckets of live trip state. The join bucket holds
	// the join code and is never purged.
	purged = []string{
		natsx.RidesStream,
		natsx.OpsStream,
		kvStream(natsx.DriverPositionsBucket),
		kvStream(natsx.DriverAssignmentsBucket),
		kvStream(natsx.ActiveRidesBucket),
	}
)

// kvStream is the stream backing KV bucket.
func kvStream(bucket string) string { return "KV_" + bucket }

// Engine is the scenario engine's lock.
type Engine interface {
	Exclusive(ctx context.Context, fn func(r engine.Reverter) error) error
}

// Streams purges JetStream streams.
type Streams interface {
	Purge(ctx context.Context, stream string) error
}

// Deployments restarts and scales app Deployments.
type Deployments interface {
	// Replicas returns name's spec.replicas.
	Replicas(ctx context.Context, name string) (int, error)
	Scale(ctx context.Context, name string, replicas int) error
	// Restart rolls name's pods by stamping its pod template.
	Restart(ctx context.Context, name string) error
	// WaitAvailable returns once every named Deployment has rolled out
	// and all its replicas are available.
	WaitAvailable(ctx context.Context, names ...string) error
}

// Counters is ops-api's in-memory evidence.
type Counters interface {
	Reset()
}

// History is history-service's admin API.
type History interface {
	DeleteGuestRides(ctx context.Context) error
}

// Join is join's admin API.
type Join interface {
	RotateCode(ctx context.Context) error
	DeleteGuests(ctx context.Context) (int, error)
}

// Step is one timed step of a reset.
type Step struct {
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs"`
	// Failed tells a failed step, or a failed recovery, from those that worked.
	Failed bool `json:"failed,omitempty"`
}

// Result is the POST /reset body.
type Result struct {
	DurationMs int64  `json:"durationMs"`
	Steps      []Step `json:"steps"`
}

// EndSessionResult is the POST /end-session body.
type EndSessionResult struct {
	GuestsDeleted int    `json:"guestsDeleted"`
	Reset         Result `json:"reset"`
}

// Stages that can fail outside the timed steps: waiting for the engine's
// lock, and end session's work before its reset.
const (
	stageLock         = "lock-engine"
	stageRotateCode   = "rotate-code"
	stageDeleteGuests = "delete-guests"
)

// StepError is every failure Reset and EndSession return, naming the step
// or stage that failed. Recovery can run another step after it, so the
// failed step is not always the last in Result.Steps.
type StepError struct {
	Step string
	Err  error
}

// Error names the step and its cause.
func (e *StepError) Error() string { return e.Step + ": " + e.Err.Error() }

// Unwrap returns the cause.
func (e *StepError) Unwrap() error { return e.Err }

// Resetter runs reset and end session.
type Resetter struct {
	Engine      Engine
	Streams     Streams
	Deployments Deployments
	Counters    Counters
	History     History
	Join        Join
	// Timeout defaults to DefaultTimeout.
	Timeout time.Duration
}

// Reset reverts every scenario, stops the simulators, purges the trip
// streams and buckets, clears the evidence, deletes guest rides, restarts
// the services holding trip state, starts the simulators and waits for all
// of them. Guests and other history are kept. On failure it stops at the
// failed step, starting the simulators again if it had stopped them, and
// returns the steps run so far with a *StepError; running it again is safe.
func (r *Resetter) Reset(ctx context.Context) (Result, error) {
	ctx, cancel := r.detach(ctx)
	defer cancel()
	var res Result
	err := r.exclusive(ctx, func(rv engine.Reverter) error {
		var err error
		res, err = r.reset(ctx, rv)
		return err
	})
	return res, err
}

// EndSession rotates the join code first, so no one joins while guests are
// removed, then deletes every guest with its history, then resets. It
// stops at the first failure and returns a *StepError.
func (r *Resetter) EndSession(ctx context.Context) (EndSessionResult, error) {
	ctx, cancel := r.detach(ctx)
	defer cancel()
	var res EndSessionResult
	err := r.exclusive(ctx, func(rv engine.Reverter) error {
		if err := r.Join.RotateCode(ctx); err != nil {
			return fmt.Errorf("end session: %w", &StepError{Step: stageRotateCode, Err: err})
		}
		n, err := r.Join.DeleteGuests(ctx)
		res.GuestsDeleted = n
		if err != nil {
			return fmt.Errorf("end session: %w", &StepError{Step: stageDeleteGuests, Err: err})
		}
		res.Reset, err = r.reset(ctx, rv)
		return err
	})
	return res, err
}

// exclusive runs fn under the engine's lock, reporting a failure to get it
// as its own stage.
func (r *Resetter) exclusive(ctx context.Context, fn func(rv engine.Reverter) error) error {
	locked := false
	err := r.Engine.Exclusive(ctx, func(rv engine.Reverter) error {
		locked = true
		return fn(rv)
	})
	if err != nil && !locked {
		return &StepError{Step: stageLock, Err: err}
	}
	return err
}

func (r *Resetter) detach(ctx context.Context) (context.Context, context.CancelFunc) {
	d := r.Timeout
	if d <= 0 {
		d = DefaultTimeout
	}
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}

type step struct {
	name string
	run  func(ctx context.Context) error
}

func (r *Resetter) reset(ctx context.Context, rv engine.Reverter) (Result, error) {
	start := time.Now()
	var res Result
	timed := func(ctx context.Context, s step) error {
		t := time.Now()
		err := s.run(ctx)
		res.Steps = append(res.Steps, Step{Name: s.name, DurationMs: time.Since(t).Milliseconds(), Failed: err != nil})
		if err != nil {
			return fmt.Errorf("reset: %w", &StepError{Step: s.name, Err: err})
		}
		return nil
	}
	// replicas holds the simulators' replica counts from before the stop,
	// which the start restores. A simulator missing from it was never
	// stopped.
	replicas := map[string]int{}
	stopSimulators := step{"stop-simulators", func(ctx context.Context) error {
		read := map[string]int{}
		for _, n := range simulators {
			c, err := r.Deployments.Replicas(ctx, n)
			if err != nil {
				return err
			}
			// 0 is a stop left behind by a reset that never finished; a
			// stopped fleet stalls the demo, so start it with one.
			read[n] = max(c, 1)
		}
		replicas = read
		for _, n := range simulators {
			if err := r.Deployments.Scale(ctx, n, 0); err != nil {
				return err
			}
		}
		return nil
	}}
	startSimulators := step{"start-simulators", func(ctx context.Context) error {
		for _, n := range simulators {
			c, ok := replicas[n]
			if !ok {
				continue
			}
			if err := r.Deployments.Scale(ctx, n, c); err != nil {
				return err
			}
		}
		return nil
	}}
	steps := []step{
		{"revert-scenarios", rv.RevertAll},
		stopSimulators,
		{"purge-streams", r.purge},
		{"clear-counters", func(context.Context) error { r.Counters.Reset(); return nil }},
		{"delete-guest-rides", r.History.DeleteGuestRides},
		{"restart-services", r.restart},
		startSimulators,
		{"wait-available", func(ctx context.Context) error {
			return r.Deployments.WaitAvailable(ctx, slices.Concat(restarted, simulators)...)
		}},
	}
	// From stopping the simulators until starting them, a failure must
	// start them again: a stopped fleet stalls the demo. A failed start is
	// not retried.
	simulatorsDown := false
	for _, s := range steps {
		switch s.name {
		case stopSimulators.name:
			simulatorsDown = true
		case startSimulators.name:
			simulatorsDown = false
		}
		if err := timed(ctx, s); err != nil {
			if simulatorsDown {
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recoveryTimeout)
				// First in the join, the step that failed stays the one errors.As finds.
				err = errors.Join(err, timed(rctx, startSimulators))
				cancel()
			}
			res.DurationMs = time.Since(start).Milliseconds()
			return res, err
		}
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func (r *Resetter) purge(ctx context.Context) error {
	for _, s := range purged {
		if err := r.Streams.Purge(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func (r *Resetter) restart(ctx context.Context) error {
	for _, n := range restarted {
		if err := r.Deployments.Restart(ctx, n); err != nil {
			return err
		}
	}
	return nil
}
