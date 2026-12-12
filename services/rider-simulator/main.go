// Command rider-simulator runs the simulated rider population in direct
// mode: it keeps 10-15 trips active by quoting and booking
// against trip-service with identity headers, follows each trip through
// query-service, and sends unsampled browsing quote traffic.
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
	"github.com/day0ops/hail/services/rider-simulator/internal/riders"
)

func main() {
	tripURL := requireEnv("TRIP_URL")
	queryURL := requireEnv("QUERY_URL")
	browseQPS, err := riders.ParseBrowseQPS(os.Getenv("BROWSE_QPS"))
	if err != nil {
		log.Fatalf("rider-simulator: %v", err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	sim, err := riders.New(riders.Config{TripURL: tripURL, QueryURL: queryURL, BrowseQPS: browseQPS})
	if err != nil {
		log.Fatalf("rider-simulator: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), func() bool { return true })
	go func() {
		log.Printf("rider-simulator: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("rider-simulator: serve: %v", err)
		}
	}()

	if err := sim.Run(ctx); err != nil {
		log.Printf("rider-simulator: run: %v", err)
	}
	log.Print("rider-simulator: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("rider-simulator: shutdown: %v", err)
	}
}

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("rider-simulator: %s is required", name)
	}
	return v
}
