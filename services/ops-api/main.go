// Command ops-api is the presenter console's backend: it steps the demo
// scenarios embedded from deploy/scenarios forward and reverts them,
// applying their manifests and actions in the cluster.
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

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/ops-api/internal/actions"
	"github.com/day0ops/hail/services/ops-api/internal/api"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
)

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("ops-api: %s is required", name)
	}
	return v
}

func main() {
	natsURL := requireEnv("NATS_URL")
	vars := scenarios.Vars{
		AppNamespace:      requireEnv("APP_NAMESPACE"),
		InfraNamespace:    requireEnv("INFRA_NAMESPACE"),
		EgressNamespace:   requireEnv("EGRESS_NAMESPACE"),
		ExternalNamespace: requireEnv("EXTERNAL_NAMESPACE"),
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}

	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}
	k, err := kube.NewInCluster()
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}
	eng, err := engine.New(k, list, vars, map[string]engine.Action{
		"kill-query-service": actions.KillQueryService{Client: k, Namespace: vars.AppNamespace},
	})
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	nc, js, err := natsx.Connect(natsURL, "ops-api")
	if err != nil {
		log.Fatalf("ops-api: connect to nats: %v", err)
	}
	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("ops-api: ensure infra: %v", err)
	}

	h := &api.API{Engine: eng}
	srv := httpx.NewServer(":"+port, h.Handler(), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ops-api: metrics serve: %v", err)
		}
	}()
	go func() {
		log.Printf("ops-api: listening on :%s with %d scenarios", port, len(list))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ops-api: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("ops-api: shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("ops-api: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("ops-api: metrics shutdown: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("ops-api: drain: %v", err)
	}
}
