// Command payment consumes TripCompleted: it charges the fare at the payment
// provider and appends PaymentCaptured or PaymentFailed to payments.<tripId>.
// Provider failures are healed by JetStream redelivery with backoff until a
// window after the event, then recorded as PaymentFailed. Trips are handled
// independently on a bounded worker pool.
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
	"github.com/day0ops/hail/services/payment/internal/capture"
)

// paymentDurable is the durable consumer name on RIDES.
const paymentDurable = "payment"

// workerPoolSize bounds concurrent Step calls.
const workerPoolSize = 32

// payer runs one capture Step per TripCompleted delivery and settles it
// with JetStream (ack or NakWithDelay).
type payer struct {
	capture *capture.Capturer
}

// run consumes cons on a worker pool until ctx is done. It returns nil only
// for a shutdown ctx asked for; any other end of consumption is an error.
func (p *payer) run(ctx context.Context, cons jetstream.Consumer) error {
	if err := natsx.ConsumeWorkers(ctx, cons, workerPoolSize, p.handle); err != nil {
		return fmt.Errorf("payment: %w", err)
	}
	return nil
}

// handle runs one delivery of msg through the capturer and acks or naks
// accordingly. Other event types and undecodable messages are acked (not
// redelivered forever).
func (p *payer) handle(msg jetstream.Msg) {
	env, ctx, err := natsx.EnvelopeFromMsg(msg)
	if err != nil {
		log.Printf("payment: poison message: decode envelope: %v", err)
		natsx.AckBestEffort(msg)
		return
	}
	if env.Type != events.TripCompleted {
		natsx.AckBestEffort(msg)
		return
	}

	meta, err := msg.Metadata()
	if err != nil {
		log.Printf("payment: %s: message metadata: %v", env.AggregateID, err)
		if nakErr := msg.Nak(); nakErr != nil {
			log.Printf("payment: %s: nak: %v", env.AggregateID, nakErr)
		}
		return
	}

	// Prefer the stream's own timestamp when the envelope carries none.
	if env.OccurredAt.IsZero() {
		env.OccurredAt = meta.Timestamp
	}

	stepCtx, cancel := context.WithTimeout(ctx, natsx.StepTimeout)
	out := p.capture.Step(stepCtx, env, int(meta.NumDelivered))
	cancel()

	if out.Done {
		natsx.AckBestEffort(msg)
	} else if err := msg.NakWithDelay(out.RetryAfter); err != nil {
		log.Printf("payment: %s: nak with delay: %v", env.AggregateID, err)
	}
}

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("payment: NATS_URL is required")
	}
	providerURL := os.Getenv("PROVIDER_URL")
	if providerURL == "" {
		log.Fatal("payment: PROVIDER_URL is required")
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("payment: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	nc, js, err := natsx.Connect(natsURL, "payment")
	if err != nil {
		log.Fatalf("payment: connect to nats: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("payment: ensure infra: %v", err)
	}

	cons, err := js.CreateOrUpdateConsumer(ctx, natsx.RidesStream, natsx.TripsDurableConfig(paymentDurable))
	if err != nil {
		log.Fatalf("payment: create consumer: %v", err)
	}

	p := &payer{capture: &capture.Capturer{
		Charger: &capture.HTTPCharger{BaseURL: providerURL, HTTP: httpx.Client()},
		Store:   &natsx.Store{JS: js},
		Clock:   time.Now,
		Window:  capture.DefaultWindow,
	}}

	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("payment: metrics serve: %v", err)
		}
	}()
	go func() {
		log.Printf("payment: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("payment: serve: %v", err)
		}
	}()

	runDone := make(chan error, 1)
	go func() {
		runDone <- p.run(ctx, cons)
	}()

	// run returning before ctx is canceled means payment has stopped
	// consuming for a reason other than shutdown (e.g. the consumer was
	// deleted): exiting non-zero here, rather than carrying on with a dead
	// consumer loop, lets Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("payment: shutting down")
	case err := <-runDone:
		log.Fatalf("payment: run exited unexpectedly: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("payment: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("payment: metrics shutdown: %v", err)
	}

	// run stops pulling new messages and waits, bounded, for in-flight Steps
	// to finish before returning.
	if err := <-runDone; err != nil {
		log.Printf("payment: run: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("payment: drain: %v", err)
	}
}
