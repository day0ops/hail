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

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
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

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("history: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	nc, js, err := natsx.Connect(natsURL, "history-service")
	if err != nil {
		log.Fatalf("history: connect to nats: %v", err)
	}

	var ready atomic.Bool
	httpSrv := httpx.NewServer(":"+port, http.NewServeMux(), func() bool { return ready.Load() && nc.IsConnected() })
	go func() {
		log.Printf("history: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("history: serve: %v", err)
		}
	}()

	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		log.Fatalf("history: open database: %v", err)
	}
	defer pool.Close()
	if err := store.Migrate(ctx, pool); err != nil {
		log.Fatalf("history: %v", err)
	}

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("history: ensure infra: %v", err)
	}
	cons, err := js.CreateOrUpdateConsumer(ctx, natsx.RidesStream, projection.ConsumerConfig())
	if err != nil {
		log.Fatalf("history: create consumer: %v", err)
	}

	p := &projection.Projector{Store: &store.Store{Pool: pool}}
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
	if err := <-runDone; err != nil {
		log.Printf("history: projection: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("history: drain: %v", err)
	}
}
