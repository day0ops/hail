// Command rider-simulator runs the simulated rider population: it keeps
// 75-85 short trips active by quoting and booking against trip-service,
// follows each trip through query-service, and sends unsampled browsing
// quote traffic. Riders authenticate with identity headers
// (AUTH_MODE=direct) or with Keycloak tokens through the gateway
// (AUTH_MODE=gateway).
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

	identity, err := newIdentity()
	if err != nil {
		log.Fatalf("rider-simulator: %v", err)
	}
	sim, err := riders.New(riders.Config{TripURL: tripURL, QueryURL: queryURL, BrowseQPS: browseQPS, Identity: identity})
	if err != nil {
		log.Fatalf("rider-simulator: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("rider-simulator: metrics serve: %v", err)
		}
	}()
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
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("rider-simulator: metrics shutdown: %v", err)
	}
}

// newIdentity builds the identity selected by AUTH_MODE.
func newIdentity() (riders.Identity, error) {
	mode, err := riders.ParseAuthMode(os.Getenv("AUTH_MODE"))
	if err != nil {
		return nil, err
	}
	if mode == riders.AuthDirect {
		return riders.DirectIdentity{}, nil
	}
	tokenURL := os.Getenv("KEYCLOAK_TOKEN_URL")
	password := os.Getenv("KEYCLOAK_SIM_PASSWORD")
	if tokenURL == "" || password == "" {
		return nil, errors.New("KEYCLOAK_TOKEN_URL and KEYCLOAK_SIM_PASSWORD are required when AUTH_MODE=gateway")
	}
	return &riders.GatewayIdentity{TokenURL: tokenURL, ClientID: "hail-sim", Password: password}, nil
}

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("rider-simulator: %s is required", name)
	}
	return v
}
