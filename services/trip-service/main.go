// Command trip-service is the sole writer of trip events: it
// exposes the rider commands (quote, book, cancel), the dispatch commands
// (assign, no-driver) and the driver-simulator commands (arrive, start,
// complete) over HTTP, loading each trip aggregate on demand and appending
// its decisions with optimistic concurrency.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/trip-service/internal/api"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
	"github.com/day0ops/hail/services/trip-service/internal/quote"
)

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("trip-service: NATS_URL is required")
	}
	pricingURL := os.Getenv("PRICING_URL")
	if pricingURL == "" {
		log.Fatal("trip-service: PRICING_URL is required")
	}
	signer, err := quote.NewSigner([]byte(os.Getenv("QUOTE_KEY")))
	if err != nil {
		log.Fatalf("trip-service: QUOTE_KEY: %v", err)
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("trip-service: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	nc, js, err := natsx.Connect(natsURL, "trip-service")
	if err != nil {
		log.Fatalf("trip-service: connect to nats: %v", err)
	}
	defer nc.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("trip-service: ensure infra: %v", err)
	}

	activeRidesKV, err := js.KeyValue(ctx, natsx.ActiveRidesBucket)
	if err != nil {
		log.Fatalf("trip-service: open %s: %v", natsx.ActiveRidesBucket, err)
	}
	driverAssignmentsKV, err := js.KeyValue(ctx, natsx.DriverAssignmentsBucket)
	if err != nil {
		log.Fatalf("trip-service: open %s: %v", natsx.DriverAssignmentsBucket, err)
	}
	positionsKV, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		log.Fatalf("trip-service: open %s: %v", natsx.DriverPositionsBucket, err)
	}

	fleet := api.NewFleet()
	go func() {
		if err := fleet.Watch(ctx, positionsKV); err != nil {
			log.Fatalf("trip-service: %v", err)
		}
	}()

	srv := &api.Server{
		Store:             &natsx.Store{JS: js},
		ActiveRides:       &kv.Reservations{KV: activeRidesKV},
		DriverAssignments: &kv.Reservations{KV: driverAssignmentsKV},
		Positions:         positionsKV,
		Fleet:             fleet,
		Signer:            signer,
		Pricing:           &pricing.Client{BaseURL: pricingURL, HTTPClient: httpx.Client()},
		Now:               time.Now,
		JS:                js,
	}

	go srv.RunSweeper(ctx)

	// Infra is already ensured by the time the server starts; readiness
	// tracks the NATS connection from here on, so a dropped connection flips
	// /readyz rather than serving commands that can't reach the store.
	httpSrv := httpx.NewServer(":"+port, srv.Handler(), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("trip-service: metrics serve: %v", err)
		}
	}()

	go func() {
		log.Printf("trip-service: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("trip-service: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("trip-service: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("trip-service: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("trip-service: metrics shutdown: %v", err)
	}
}
