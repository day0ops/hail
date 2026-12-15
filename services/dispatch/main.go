// Command dispatch consumes RideRequested: for each trip it calls
// matching, assigns the driver through trip-service, and relies on
// JetStream redelivery with backoff to self-heal a trip whose matching or
// trip-service call failed, up to an overall deadline after which it gives
// up with no-driver. Trips are handled independently on a bounded worker
// pool, so one stalled trip never blocks the others.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/dispatch/internal/clients"
	"github.com/day0ops/hail/services/dispatch/internal/saga"
)

// dispatchDurable is the durable consumer name on RIDES.
const dispatchDurable = "dispatch"

// workerPoolSize bounds concurrent Step calls, so a stalled trip can't block
// the others. One Step can make up to 5 match and assign round trips, each
// bounded by its client's timeout, so natsx.StepTimeout caps it inside the
// consumer's AckWait.
const workerPoolSize = 32

// defaultMatchTimeout bounds one matching call. It exceeds the fault
// scenario's 12 s injected delay, so a delayed match still lands (spec 7.2),
// and stays under natsx.StepTimeout so the nak still beats AckWait.
const defaultMatchTimeout = 15 * time.Second

// matchTimeout reads MATCH_TIMEOUT, a Go duration, defaulting to
// defaultMatchTimeout. It must be positive and below natsx.StepTimeout.
func matchTimeout(getenv func(string) string) (time.Duration, error) {
	raw := getenv("MATCH_TIMEOUT")
	if raw == "" {
		return defaultMatchTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("MATCH_TIMEOUT: %w", err)
	}
	if d <= 0 || d >= natsx.StepTimeout {
		return 0, fmt.Errorf("MATCH_TIMEOUT %s must be positive and below %s", d, natsx.StepTimeout)
	}
	return d, nil
}

// opsMatchSubject is the OPS telemetry subject published for every Step.
const opsMatchSubject = "ops.match"

// opsMatchEvent is the ops.match telemetry payload.
type opsMatchEvent struct {
	TripID    string `json:"tripId"`
	Outcome   string `json:"outcome"`
	Attempt   int    `json:"attempt"`
	LatencyMs int64  `json:"latencyMs"`
}

// dispatcher runs one Step per RideRequested delivery and reports its
// outcome to JetStream (ack or NakWithDelay) and to OPS telemetry.
type dispatcher struct {
	saga *saga.Saga
	js   jetstream.JetStream
}

// run consumes cons on a worker pool until ctx is done. It returns nil only
// for a shutdown ctx asked for; any other end of consumption is an error.
func (d *dispatcher) run(ctx context.Context, cons jetstream.Consumer) error {
	if err := natsx.ConsumeWorkers(ctx, cons, workerPoolSize, d.handle); err != nil {
		return fmt.Errorf("dispatch: %w", err)
	}
	return nil
}

// handle runs one delivery of msg through the saga and acks or naks
// accordingly. Decoding failures are poison messages: they're acked (not
// redelivered forever) and logged.
func (d *dispatcher) handle(msg jetstream.Msg) {
	env, ctx, err := natsx.EnvelopeFromMsg(msg)
	if err != nil {
		log.Printf("dispatch: poison message: decode envelope: %v", err)
		natsx.AckBestEffort(msg)
		return
	}
	if env.Type != events.RideRequested {
		natsx.AckBestEffort(msg)
		return
	}

	data, err := events.Decode[events.RideRequestedData](env)
	if err != nil {
		log.Printf("dispatch: poison message: decode %s %s: %v", env.Type, env.AggregateID, err)
		natsx.AckBestEffort(msg)
		return
	}

	meta, err := msg.Metadata()
	if err != nil {
		log.Printf("dispatch: %s: message metadata: %v", env.AggregateID, err)
		if nakErr := msg.Nak(); nakErr != nil {
			log.Printf("dispatch: %s: nak: %v", env.AggregateID, nakErr)
		}
		return
	}

	stepCtx, cancel := context.WithTimeout(ctx, natsx.StepTimeout)
	start := time.Now()
	out := d.saga.Step(stepCtx, env.AggregateID, data.Pickup, env.OccurredAt, int(meta.NumDelivered))
	latency := time.Since(start)
	cancel()

	// Ack/nak before the ops.match publish: a JS publish waits for its own
	// ack from the server, and the redelivery decision shouldn't wait on
	// best-effort telemetry.
	if out.Done {
		natsx.AckBestEffort(msg)
	} else if err := msg.NakWithDelay(out.RetryAfter); err != nil {
		log.Printf("dispatch: %s: nak with delay: %v", env.AggregateID, err)
	}

	if err := natsx.Publish(ctx, d.js, opsMatchSubject, opsMatchEvent{
		TripID:    env.AggregateID,
		Outcome:   out.Result,
		Attempt:   int(meta.NumDelivered),
		LatencyMs: latency.Milliseconds(),
	}); err != nil {
		log.Printf("dispatch: %s: publish %s: %v", env.AggregateID, opsMatchSubject, err)
	}
}

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("dispatch: NATS_URL is required")
	}
	matchingURL := os.Getenv("MATCHING_URL")
	if matchingURL == "" {
		log.Fatal("dispatch: MATCHING_URL is required")
	}
	tripURL := os.Getenv("TRIP_URL")
	if tripURL == "" {
		log.Fatal("dispatch: TRIP_URL is required")
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("dispatch: %v", err)
	}
	matchHTTP := httpx.Client()
	matchHTTP.Timeout, err = matchTimeout(os.Getenv)
	if err != nil {
		log.Fatalf("dispatch: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	nc, js, err := natsx.Connect(natsURL, "dispatch")
	if err != nil {
		log.Fatalf("dispatch: connect to nats: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("dispatch: ensure infra: %v", err)
	}

	cons, err := js.CreateOrUpdateConsumer(ctx, natsx.RidesStream, natsx.TripsDurableConfig(dispatchDurable))
	if err != nil {
		log.Fatalf("dispatch: create consumer: %v", err)
	}

	d := &dispatcher{
		saga: &saga.Saga{
			Matcher: &clients.Matching{BaseURL: matchingURL, HTTP: matchHTTP},
			Trips:   &clients.Trips{BaseURL: tripURL, HTTP: httpx.Client()},
			Clock:   time.Now,
		},
		js: js,
	}

	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("dispatch: metrics serve: %v", err)
		}
	}()
	go func() {
		log.Printf("dispatch: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("dispatch: serve: %v", err)
		}
	}()

	runDone := make(chan error, 1)
	go func() {
		runDone <- d.run(ctx, cons)
	}()

	// run returning before ctx is canceled means dispatch has stopped
	// consuming for a reason other than shutdown (e.g. the consumer was
	// deleted): exiting non-zero here, rather than carrying on with a dead
	// consumer loop, lets Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("dispatch: shutting down")
	case err := <-runDone:
		log.Fatalf("dispatch: run exited unexpectedly: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("dispatch: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("dispatch: metrics shutdown: %v", err)
	}

	// run stops pulling new messages and waits, bounded, for in-flight Steps
	// to finish before returning.
	if err := <-runDone; err != nil {
		log.Printf("dispatch: run: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("dispatch: drain: %v", err)
	}
}
