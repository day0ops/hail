// Command rogue is the attacker workload (spec 7.2): it runs in its own
// namespace and identity and, on ops-api's request, probes what an
// attacker inside the mesh could reach, reporting each result.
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
	"github.com/day0ops/hail/services/rogue/internal/probes"
)

// The nats-dump probe stops at natsWant trip events or after natsWindow,
// which stays inside the client timeout ops-api allows a probe.
const (
	natsWindow = 10 * time.Second
	natsWant   = 5
)

// exfilURL is the outside host the exfil probe uploads to, reached through
// the egress waypoint.
const exfilURL = "http://exfil.example"

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("rogue: %s is required", name)
	}
	return v
}

// handler serves POST /probes/{name} with a probes.Request body, answering
// the probe's api.ProbeResult.
func handler(p *probes.Prober) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /probes/{name}", func(w http.ResponseWriter, r *http.Request) {
		var req probes.Request
		if err := httpx.ReadJSON(r, &req); err != nil {
			httpx.WriteBodyError(w, err)
			return
		}
		res, err := p.Run(r.Context(), r.PathValue("name"), req)
		switch {
		case errors.Is(err, probes.ErrUnknownProbe):
			httpx.WriteError(w, http.StatusNotFound, "unknown_probe", err.Error())
		case errors.Is(err, probes.ErrMissingInput):
			httpx.WriteError(w, http.StatusBadRequest, "missing_input", err.Error())
		case err != nil:
			httpx.WriteError(w, http.StatusInternalServerError, "internal", err.Error())
		default:
			log.Printf("rogue: probe %s: %s %s", res.Probe, res.Outcome, res.Detail)
			httpx.WriteJSON(w, http.StatusOK, res)
		}
	})
	return mux
}

func main() {
	app := requireEnv("APP_NAMESPACE")
	p := &probes.Prober{
		HTTP:       httpx.Client(),
		HistoryURL: "http://history-service." + app,
		TripURL:    "http://trip-service." + app,
		ExfilURL:   exfilURL,
		NatsURL:    requireEnv("NATS_URL"),
		NatsWindow: natsWindow,
		NatsWant:   natsWant,
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	srv := httpx.NewServer(":"+port, handler(p), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("rogue: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		log.Printf("rogue: listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("rogue: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("rogue: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("rogue: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("rogue: metrics shutdown: %v", err)
	}
}
