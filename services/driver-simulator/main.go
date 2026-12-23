// Command driver-simulator runs the simulated driver fleet: it moves cars
// along OSRM routes, publishes their positions to the driver_positions KV
// bucket and drives each assigned trip through arrive, start and complete
// against trip-service. State is rebuilt from RIDES on start, so a restart
// resumes trips in flight.
package main

import (
	"context"
	"errors"
	"log"
	"math/rand"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/services/driver-simulator/internal/fleet"
)

// Fleet sizing. maxFleet covers the rider-simulator's trips (up to 9),
// the 100-guest cap and minIdle, rounded up, so real riders always find a
// driver.
const (
	initialFleet = 20
	minIdle      = 8
	maxFleet     = 120
)

func main() {
	natsURL := requireEnv("NATS_URL")
	osrmURL := requireEnv("OSRM_URL")
	tripURL := requireEnv("TRIP_URL")

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("driver-simulator: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	nc, js, err := natsx.Connect(natsURL, "driver-simulator")
	if err != nil {
		log.Fatalf("driver-simulator: connect to nats: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("driver-simulator: ensure infra: %v", err)
	}
	positions, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		log.Fatalf("driver-simulator: open %s: %v", natsx.DriverPositionsBucket, err)
	}

	f := fleet.New(fleet.Config{
		Router:      &osrm.Client{BaseURL: osrmURL, HTTP: httpx.Client()},
		Commands:    &fleet.HTTPCommands{BaseURL: tripURL, HTTP: httpx.Client()},
		Positions:   fleet.NATSPositions{KV: positions},
		Stream:      fleet.NATSStream{JS: js},
		Rand:        rand.New(rand.NewSource(time.Now().UnixNano())),
		InitialSize: initialFleet,
		MinIdle:     minIdle,
		MaxSize:     maxFleet,
	})

	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("driver-simulator: metrics serve: %v", err)
		}
	}()
	go func() {
		log.Printf("driver-simulator: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("driver-simulator: serve: %v", err)
		}
	}()

	runDone := make(chan error, 1)
	go func() { runDone <- f.Run(ctx) }()

	// Run returning before ctx is canceled means the fleet stopped for a
	// reason other than shutdown (failed rebuild, dead event stream):
	// exiting non-zero lets Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("driver-simulator: shutting down")
	case err := <-runDone:
		log.Fatalf("driver-simulator: run exited unexpectedly: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("driver-simulator: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("driver-simulator: metrics shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		log.Printf("driver-simulator: run: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("driver-simulator: drain: %v", err)
	}
}

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("driver-simulator: %s is required", name)
	}
	return v
}
