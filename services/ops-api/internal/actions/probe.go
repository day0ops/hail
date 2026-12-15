package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/pkg/api"
)

// HistoryTarget is the rider whose history the history-forge probe reads
// (demo-rider-1).
const HistoryTarget = "00000000-0000-0000-0001-000000000001"

// DetailNoTrip is the trip-complete result's detail when no trip may be
// completed.
const DetailNoTrip = "no in-progress simulated trip"

// DetailSkipped is the detail of a probe not run because the step's time
// budget was spent.
const DetailSkipped = "skipped: step time budget spent"

// ProbeReserve is what Do leaves of its caller's deadline, so the engine can
// still record the step after the probes.
const ProbeReserve = 10 * time.Second

// RogueTimeout is the HTTP client timeout for calls to rogue. It is above
// rogue's own outbound timeouts, so a hung target is reported by rogue
// rather than cut off here.
const RogueTimeout = 15 * time.Second

// tripPoll is how often RogueProbe looks for an eligible trip while waiting.
const tripPoll = 500 * time.Millisecond

// VerifyTripID is the trip trip-complete targets when verifying. No trip has
// it, so a call the mesh still allows changes nothing: trip-service answers
// 404.
const VerifyTripID = "00000000-0000-0000-0000-000000000000"

// verifyPoll is the pause between attempts at a probe not yet denied.
const verifyPoll = time.Second

// TripPicker picks the trip the trip-complete probe completes.
type TripPicker interface {
	// PickProbeTrip returns an in-progress trip of a simulated, non-guest
	// rider, or false if there is none.
	PickProbeTrip() (string, bool)
}

// ProbePublisher announces probe results.
type ProbePublisher interface {
	// PublishProbe publishes res on ops.probe, best effort.
	PublishProbe(ctx context.Context, res api.ProbeResult)
}

// RogueProbe runs a rogue-probe step: it asks the rogue workload to run
// each of the step's probes in order and publishes every result. A probe
// that cannot run is published as an error result rather than failing the
// step, so the console always shows what happened.
type RogueProbe struct {
	HTTP *http.Client
	// RogueURL is the rogue Service, http://rogue.<rogue namespace>.
	RogueURL string
	Trips    TripPicker
	Results  ProbePublisher
	// TripWait is the longest trip-complete waits for an eligible trip. The
	// wait is also capped at half of the step's remaining budget.
	TripWait time.Duration
}

type probeRequest struct {
	TargetRiderID string `json:"targetRiderId,omitempty"`
	TripID        string `json:"tripId,omitempty"`
}

// Do runs step.Probes in order within ctx's deadline less ProbeReserve.
// Probes the budget leaves no time for are published as skipped.
func (r RogueProbe) Do(ctx context.Context, _ string, step scenarios.Step) error {
	pctx := ctx
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		pctx, cancel = context.WithDeadline(ctx, d.Add(-ProbeReserve))
		defer cancel()
	}
	for _, name := range step.Probes {
		res := api.ProbeResult{Outcome: api.ProbeError, Detail: DetailSkipped}
		if pctx.Err() == nil {
			res = r.run(pctx, name)
		}
		res.Probe = name
		if res.At.IsZero() {
			res.At = time.Now().UTC()
		}
		r.Results.PublishProbe(ctx, res)
	}
	return nil
}

// Verify reruns each of probes until the mesh denies it, within ctx's
// deadline less ProbeReserve. It publishes nothing: it checks a step is in
// effect and is not the presenter's attack. trip-complete targets
// VerifyTripID, so verifying never completes a real trip.
func (r RogueProbe) Verify(ctx context.Context, probes []string) error {
	if d, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Add(-ProbeReserve))
		defer cancel()
	}
	start := time.Now()
	for _, name := range probes {
		req := probeRequest{}
		switch name {
		case "history-forge":
			req.TargetRiderID = HistoryTarget
		case "trip-complete":
			req.TripID = VerifyTripID
		}
		for {
			res, err := r.call(ctx, name, req)
			if err == nil && res.Outcome == api.ProbeDenied {
				break
			}
			last := fmt.Sprintf("%s %s", res.Outcome, res.Detail)
			if err != nil {
				last = err.Error()
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("probe %s not denied after %s: %s", name, time.Since(start).Round(time.Second), last)
			case <-time.After(verifyPoll):
			}
		}
	}
	return nil
}

// Undo does nothing: probes leave nothing to revert.
func (RogueProbe) Undo(context.Context, string) error { return nil }

func (r RogueProbe) run(ctx context.Context, name string) api.ProbeResult {
	var req probeRequest
	switch name {
	case "history-forge":
		req.TargetRiderID = HistoryTarget
	case "trip-complete":
		id, err := r.waitForTrip(ctx)
		if err != nil {
			return api.ProbeResult{Outcome: api.ProbeError, Detail: err.Error()}
		}
		req.TripID = id
	}
	res, err := r.call(ctx, name, req)
	if err != nil {
		return api.ProbeResult{Outcome: api.ProbeError, Detail: err.Error()}
	}
	return res
}

// errNoTrip is waitForTrip's error when no eligible trip appeared in time.
var errNoTrip = errors.New(DetailNoTrip)

// waitForTrip polls for an eligible trip for up to TripWait, and at most
// half of ctx's remaining time, so the probe call still fits after it.
func (r RogueProbe) waitForTrip(ctx context.Context) (string, error) {
	wait := r.TripWait
	if d, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(d)/2)
	}
	deadline := time.Now().Add(wait)
	for {
		if id, ok := r.Trips.PickProbeTrip(); ok {
			return id, nil
		}
		if time.Now().Add(tripPoll).After(deadline) {
			return "", errNoTrip
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(tripPoll):
		}
	}
}

func (r RogueProbe) call(ctx context.Context, name string, body probeRequest) (api.ProbeResult, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return api.ProbeResult{}, err
	}
	u := r.RogueURL + "/probes/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return api.ProbeResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return api.ProbeResult{}, fmt.Errorf("rogue: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return api.ProbeResult{}, fmt.Errorf("rogue: status %d", resp.StatusCode)
	}
	var res api.ProbeResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return api.ProbeResult{}, fmt.Errorf("rogue: decode result: %w", err)
	}
	return res, nil
}
