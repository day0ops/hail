// Command query-service is the live read side: it projects every trip and
// driver position in memory and streams snapshots and deltas to the rider
// app and the ops console over Server-Sent Events.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/query-service/internal/feed"
	"github.com/day0ops/hail/services/query-service/internal/projection"
	"github.com/day0ops/hail/services/query-service/internal/stream"
)

func main() {
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("query: NATS_URL is required")
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("query: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	nc, js, err := natsx.Connect(natsURL, "query-service")
	if err != nil {
		log.Fatalf("query: connect to nats: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("query: ensure infra: %v", err)
	}
	positions, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		log.Fatalf("query: open %s: %v", natsx.DriverPositionsBucket, err)
	}

	proj := projection.New()
	// A pod's hostname is its name.
	pod, err := os.Hostname()
	if err != nil {
		log.Fatalf("query: hostname: %v", err)
	}
	f := &feed.Feed{JS: js, KV: positions, Proj: proj, Pod: pod}

	ready := func() bool { return f.Ready() && nc.IsConnected() }
	httpSrv := httpx.NewServer(":"+port, stream.Handler(proj, stream.DefaultHeartbeat), ready)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("query: metrics serve: %v", err)
		}
	}()
	// Tie request contexts to shutdown so open SSE streams end and
	// Shutdown does not wait on them.
	httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }
	go func() {
		log.Printf("query: listening on :%s", port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("query: serve: %v", err)
		}
	}()

	runDone := make(chan error, 1)
	go func() { runDone <- f.Run(ctx) }()

	// Feed stopping before ctx is canceled leaves stale projections, so exit
	// non-zero and let Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("query: shutting down")
	case err := <-runDone:
		log.Fatalf("query: feed exited unexpectedly: %v", err)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("query: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("query: metrics shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		log.Printf("query: feed: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("query: drain: %v", err)
	}
}
