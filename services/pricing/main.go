// Command pricing is the pricing service: it computes a fare for a
// pickup/dropoff pair under one of two versioned formulas. Its
// v1 and v2 deployments are the hop the mesh canary and identity-routing
// scenarios split traffic between, so the serving version is visible in
// both the response body and the x-pricing-version response header.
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

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/fare"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/httpx"
)

// versionHeader carries the serving pricing version on every /quote
// response, so the mesh scenarios can see the split without parsing the
// body.
const versionHeader = "x-pricing-version"

// newHandler builds the /quote handler for the given serving version.
func newHandler(version string) http.Handler {
	mux := http.NewServeMux()
	quote := httpx.AllowMethod(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var req api.PriceRequest
		if err := httpx.ReadJSON(r, &req); err != nil {
			httpx.WriteBodyError(w, err)
			return
		}

		if !geo.Contains(req.Pickup) || !geo.Contains(req.Dropoff) {
			httpx.WriteError(w, http.StatusBadRequest, "outside_service_area", "pickup and dropoff must both be inside the service area")
			return
		}

		distanceM := geo.HaversineMeters(req.Pickup, req.Dropoff)
		fareCents, err := fare.Compute(version, distanceM)
		if err != nil {
			// main validates VERSION at startup, so this can't happen in
			// practice; surfacing it as a 500 beats silently mispricing.
			log.Printf("pricing: compute fare: %v", err)
			httpx.WriteError(w, http.StatusInternalServerError, "internal", "failed to compute fare")
			return
		}

		httpx.WriteJSON(w, http.StatusOK, api.PriceResponse{
			FareCents: fareCents,
			Currency:  "USD",
			Version:   version,
		})
	})
	mux.HandleFunc("/quote", func(w http.ResponseWriter, r *http.Request) {
		// Set before any branch, so the mesh scenarios can read the serving
		// version off every response, including errors.
		w.Header().Set(versionHeader, version)
		quote(w, r)
	})
	return mux
}

func main() {
	version := os.Getenv("VERSION")
	if version != "v1" && version != "v2" {
		log.Fatalf("pricing: VERSION must be v1 or v2, got %q", version)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	srv := httpx.NewServer(":"+port, newHandler(version), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("pricing: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		log.Printf("pricing: listening on :%s (version=%s)", port, version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("pricing: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("pricing: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("pricing: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("pricing: metrics shutdown: %v", err)
	}
}
