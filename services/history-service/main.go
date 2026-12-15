// Command history-service projects finished trips and their payment
// outcomes from RIDES into the history Postgres database.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/history-service/internal/api"
	"github.com/day0ops/hail/services/history-service/internal/projection"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("history: NATS_URL is required")
	}
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("history: DATABASE_URL is required")
	}

	seedTimeZone := os.Getenv("SEED_TIME_ZONE")
	if seedTimeZone == "" {
		seedTimeZone = "UTC"
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("history: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	adminPort := os.Getenv("ADMIN_PORT")
	if adminPort == "" {
		adminPort = "9090"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	nc, js, err := natsx.Connect(natsURL, "history-service")
	if err != nil {
		log.Fatalf("history: connect to nats: %v", err)
	}

	// pgxpool connects lazily, so the pool exists before the database is
	// reachable and the servers can start serving health immediately.
	pool, err := store.NewPool(ctx, databaseURL, seedTimeZone)
	if err != nil {
		log.Fatalf("history: %v", err)
	}
	defer pool.Close()
	st := &store.Store{Pool: pool}
	h := &api.API{Store: st}

	var ready atomic.Bool
	httpSrv := httpx.NewServer(":"+port, h.PublicHandler(), func() bool { return ready.Load() && nc.IsConnected() })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("history: metrics serve: %v", err)
		}
	}()
	adminSrv := &http.Server{
		Addr:              ":" + adminPort,
		Handler:           h.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("history: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("history: serve: %v", err)
		}
	}()

	if err := store.Migrate(ctx, pool); err != nil {
		log.Fatalf("history: %v", err)
	}

	// Started after Migrate so an admin delete cannot hit a missing table.
	go func() {
		log.Printf("history: admin listening on :%s", adminPort)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("history: admin serve: %v", err)
		}
	}()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("history: ensure infra: %v", err)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, natsx.RidesStream, projection.ConsumerConfig())
	if err != nil {
		log.Fatalf("history: create consumer: %v", err)
	}

	p := &projection.Projector{Store: st}
	runDone := make(chan error, 1)
	go func() { runDone <- p.Run(ctx, cons) }()
	ready.Store(true)

	// The projection stopping before shutdown leaves history stale, so exit
	// non-zero and let Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("history: shutting down")
	case err := <-runDone:
		log.Fatalf("history: projection exited unexpectedly: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("history: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("history: metrics shutdown: %v", err)
	}
	if err := adminSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("history: admin shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		log.Printf("history: projection: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("history: drain: %v", err)
	}
}
