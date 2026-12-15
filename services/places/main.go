// Command places is the place search service: search-as-you-type over a
// San Francisco gazetteer of addresses and POIs, and reverse lookup for
// map clicks. The gazetteer is a file baked into the hail-places-data image
// and copied next to the pod by an initContainer.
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
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/services/places/internal/api"
	"github.com/day0ops/hail/services/places/internal/gazetteer"
)

func main() {
	dataPath := os.Getenv("PLACES_DATA")
	osrmURL := os.Getenv("OSRM_URL")
	if dataPath == "" || osrmURL == "" {
		log.Fatal("places: PLACES_DATA and OSRM_URL are required")
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	start := time.Now()
	idx, err := gazetteer.LoadFile(dataPath)
	if err != nil {
		log.Fatalf("places: load gazetteer: %v", err)
	}
	log.Printf("places: loaded %d entries in %s", idx.Len(), time.Since(start).Round(time.Millisecond))

	snap := &osrm.Client{BaseURL: osrmURL, HTTP: httpx.Client()}
	srv := httpx.NewServer(":"+port, api.New(idx, snap), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("places: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		log.Printf("places: listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("places: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("places: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("places: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("places: metrics shutdown: %v", err)
	}
}
